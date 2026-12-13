package filesystem

import (
	"context"
	"errors"
	"image/png"
	"io"
	"math"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"

	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/models"
)

// Share compiled code only. Each call owns its guest memory and document.
var pdfCode = wazero.NewCompilationCache()
var pdfSlot = make(chan struct{}, 1)

type pdfDocument struct {
	instance pdfium.Pdfium
	ref      references.FPDF_DOCUMENT
	count    int
}

func (s *Service) withPDF(ctx context.Context, path string, use func(pdfDocument) error) error {
	select {
	case pdfSlot <- struct{}{}:
		defer func() { <-pdfSlot }()
	case <-ctx.Done():
		return ctx.Err()
	}
	data, _, err := s.readRegular(ctx, path, s.limits.MaxFileBytes)
	if errors.Is(err, errReadLimit) || errors.Is(err, errNotRegular) {
		return minsherrors.InvalidInputf("PDF must be a regular file within max_file_bytes")
	}
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return minsherrors.InvalidInputf("empty PDF")
	}
	runtime := wazero.NewRuntimeConfig().WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
		WithCloseOnContextDone(true).WithMemoryLimitPages(4096).WithCompilationCache(pdfCode)
	// An explicit empty filesystem disables the library's default host root mount.
	pool, err := webassembly.Init(webassembly.Config{
		Context: ctx, RuntimeConfig: runtime, FSConfig: wazero.NewFSConfig(),
		Stdout: io.Discard, Stderr: io.Discard, MaxTotal: 1,
	})
	if err != nil {
		return minsherrors.InvalidInputf("PDF renderer initialization failed")
	}
	defer pool.Close()
	instance, err := pool.GetInstanceWithContext(ctx)
	if err != nil {
		return minsherrors.InvalidInputf("PDF renderer is unavailable")
	}
	defer instance.Close()
	doc, err := instance.OpenDocument(&requests.OpenDocument{File: &data})
	if err != nil {
		return minsherrors.InvalidInputf("cannot open PDF (invalid or password protected)")
	}
	defer instance.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})
	count, err := instance.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc.Document})
	if err != nil || count.PageCount < 1 {
		return minsherrors.InvalidInputf("cannot read PDF page count")
	}
	return use(pdfDocument{instance: instance, ref: doc.Document, count: count.PageCount})
}

func (d pdfDocument) size(n int) (models.PDFPageSize, error) {
	r, err := d.instance.FPDF_GetPageSizeByIndex(&requests.FPDF_GetPageSizeByIndex{Document: d.ref, Index: n - 1})
	if err != nil || !(r.Width > 0 && r.Height > 0) || math.IsInf(r.Width, 0) || math.IsInf(r.Height, 0) {
		return models.PDFPageSize{}, minsherrors.InvalidInputf("invalid dimensions on page %d", n)
	}
	return models.PDFPageSize{Page: n, Width: r.Width, Height: r.Height}, nil
}

// PageRangeError is produced only after opening and counting an authorized PDF.
type PageRangeError struct{ *minsherrors.InvalidInputError }

func (e *PageRangeError) Unwrap() error { return e.InvalidInputError }

func (s *Service) PDFInfo(ctx context.Context, path string, start, limit int) (*models.PDFInfo, error) {
	if start < 1 || limit < 1 || limit > 64 {
		return nil, minsherrors.InvalidInputf("start_page must be positive and limit must be 1..64")
	}
	var result models.PDFInfo
	err := s.withPDF(ctx, path, func(d pdfDocument) error {
		if start > d.count {
			return &PageRangeError{minsherrors.InvalidInputf("start page is outside 1..%d", d.count)}
		}
		result.PageCount = d.count
		count := min(limit, d.count-start+1)
		for i := 0; i < count; i++ {
			size, err := d.size(start + i)
			if err != nil {
				return err
			}
			result.Pages = append(result.Pages, size)
		}
		if count < d.count-start+1 {
			result.NextPage = start + count
		}
		return nil
	})
	return &result, err
}

func (d pdfDocument) text(page requests.Page, n, offset int) (models.PDFPage, error) {
	result := models.PDFPage{Page: n}
	loaded, err := d.instance.FPDFText_LoadPage(&requests.FPDFText_LoadPage{Page: page})
	if err != nil {
		return result, minsherrors.InvalidInputf("cannot load text on page %d", n)
	}
	defer d.instance.FPDFText_ClosePage(&requests.FPDFText_ClosePage{TextPage: loaded.TextPage})
	count, err := d.instance.FPDFText_CountChars(&requests.FPDFText_CountChars{TextPage: loaded.TextPage})
	if err != nil || offset > count.Count {
		return result, minsherrors.InvalidInputf("cannot read text at this offset on page %d", n)
	}
	value := ""
	length := min(2048, count.Count-offset)
	if length > 0 {
		r, err := d.instance.FPDFText_GetText(&requests.FPDFText_GetText{TextPage: loaded.TextPage, StartIndex: offset, Count: length})
		if err != nil {
			return result, minsherrors.InvalidInputf("cannot extract text on page %d", n)
		}
		value = r.Text
	}
	result.Text = &value
	if length < count.Count-offset {
		result.NextOffset = offset + length
	}
	return result, nil
}

func (d pdfDocument) image(page requests.Page, n, side int) (models.PDFPage, error) {
	result := models.PDFPage{Page: n}
	if _, err := d.size(n); err != nil {
		return result, err
	}
	r, err := d.instance.RenderPageInPixels(&requests.RenderPageInPixels{Page: page, Width: side, Height: side})
	if err != nil {
		return result, minsherrors.InvalidInputf("cannot render page %d", n)
	}
	defer r.Cleanup()
	img := r.Result.RenderedImage
	var out imageBuffer
	if err := png.Encode(&out, img); err != nil {
		return result, err
	}
	result.Width, result.Height = img.Bounds().Dx(), img.Bounds().Dy()
	result.PNG = out.buffer.Bytes()
	return result, nil
}

func (s *Service) PDFReadPages(ctx context.Context, path, format string, numbers []int, side, offset int) (*models.PDFPages, error) {
	if len(numbers) < 1 || len(numbers) > 8 {
		return nil, minsherrors.InvalidInputf("pages must contain 1..8 one-based page numbers")
	}
	if format != "text" && format != "image" {
		return nil, minsherrors.InvalidInputf("format must be text or image")
	}
	if side < 1 || side > 2048 || offset < 0 || offset > 0 && (format != "text" || len(numbers) != 1) {
		return nil, minsherrors.InvalidInputf("max_side must be 1..2048; offset_chars requires a single text page")
	}
	result := &models.PDFPages{Format: format}
	err := s.withPDF(ctx, path, func(d pdfDocument) error {
		result.PageCount = d.count
		for _, n := range numbers {
			if n < 1 || n > d.count {
				return &PageRangeError{minsherrors.InvalidInputf("page %d is outside 1..%d", n, d.count)}
			}
		}
		remaining := maxImageBytes
		for i, n := range numbers {
			if err := ctx.Err(); err != nil {
				return err
			}
			page := requests.Page{ByIndex: &requests.PageByIndex{Document: d.ref, Index: n - 1}}
			var item models.PDFPage
			var err error
			if format == "text" {
				item, err = d.text(page, n, offset)
			} else {
				item, err = d.image(page, n, side)
			}
			if i > 0 && (errors.Is(err, errImageSize) || len(item.PNG) > remaining) {
				result.RemainingPages = numbers[i:]
				break
			}
			if err != nil {
				return err
			}
			remaining -= len(item.PNG)
			result.Pages = append(result.Pages, item)
		}
		return nil
	})
	return result, err
}
