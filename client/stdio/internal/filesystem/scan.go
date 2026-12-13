package filesystem

import (
	"bytes"
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
)

// Bound both concurrent file opens and how far ahead of the ordered
// response a search can read.
const SearchWidth = 3
const SearchBatch = 32

type TextScanner struct {
	used    int64
	buffers [SearchBatch][]byte
}

type ScanResult struct {
	Data  []byte
	First int
	Err   error
}

var (
	ErrSearchBudget = errors.New("search byte budget exhausted")
	errNotText      = errors.New("not a text file")
)

// Scan reads already selected relative paths. Results are ordered, and
// their buffers stay valid until the next batch in this search.
func (s *TextScanner) Scan(ctx context.Context, service *Service, names []string, needle []byte, workers chan struct{}) []ScanResult {
	remaining := max(service.limits.MaxSearchBytes-s.used, 0)
	limit := min(remaining, service.limits.MaxFileBytes)
	n := min(len(names), SearchWidth, max(1, int(remaining/service.limits.MaxFileBytes)))
	if n == 0 {
		return nil
	}
	names = names[:min(len(names), SearchBatch)]
	var root *os.File
	if service.noLinks && len(names) > 1 {
		if err := ctx.Err(); err != nil {
			return []ScanResult{{Err: err}}
		}
		var err error
		root, err = service.anchor.Open(".")
		if err != nil {
			return []ScanResult{{Err: err}}
		}
		defer root.Close()
	}
	for i := 1; i < n; i++ {
		select {
		case workers <- struct{}{}:
		default:
			n = i
		}
	}
	results := make([]ScanResult, len(names))
	var costs [SearchBatch]int64
	read := func(i int) {
		data, _, err := service.readInto(ctx, names[i], limit, s.buffers[i], root)
		costs[i] = int64(len(data))
		if err != nil {
			if errors.Is(err, errReadLimit) && limit < service.limits.MaxFileBytes {
				err = ErrSearchBudget
			}
			results[i].Err = err
			return
		}
		s.buffers[i] = data
		if !plainText(data) {
			results[i].Err = errNotText
			return
		}
		results[i] = ScanResult{Data: data, First: bytes.Index(data, needle)}
	}
	// Each reader gets a share of the remaining budget and stops before
	// claiming a file it might not be able to finish. The claimed indices
	// always form a prefix, even if readers finish out of order.
	var next atomic.Uint32
	work := func() {
		budget := remaining / int64(n)
		for {
			i := int(next.Add(1)) - 1
			if i >= len(names) {
				return
			}
			read(i)
			budget -= costs[i]
			if budget < service.limits.MaxFileBytes || ctx.Err() != nil {
				return
			}
		}
	}
	var wg sync.WaitGroup
	for i := 1; i < n; i++ {
		wg.Go(func() { defer func() { <-workers }(); work() })
	}
	work()
	wg.Wait()
	count := min(int(next.Load()), len(names))
	for _, used := range costs[:count] {
		s.used += used
	}
	return results[:count]
}
