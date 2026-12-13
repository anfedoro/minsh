package filesystem

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"minsh/client/stdio/internal/models"
)

func TestReadPagesPreserveUTF8AndLineBoundaries(t *testing.T) {
	svc, root := newTestService(t)
	content := strings.Repeat("я🔧\r\n\x01", 25000)
	writeFile(t, filepath.Join(root, "text"), content)
	req := &models.ReadRequest{Path: "text", MaxBytes: 80001}
	var joined strings.Builder
	pages := 0
	for {
		page, err := svc.Read(req)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		joined.WriteString(page.Content)
		if !page.Truncated {
			if page.NextOffsetBytes != 0 {
				t.Fatal("unexpected final offset")
			}
			break
		}
		if page.NextOffsetBytes <= req.OffsetBytes || page.NextOffsetBytes != joined.Len() {
			t.Fatal("wrong continuation", page.NextOffsetBytes)
		}
		req.OffsetBytes = page.NextOffsetBytes
	}
	if pages < 2 || joined.String() != content {
		t.Fatal("page reconstruction failed")
	}
}

func TestListAndSearchPageContinuations(t *testing.T) {
	svc, root := newTestService(t)
	var want []string
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("file-%d", i)
		want = append(want, name)
		writeFile(t, filepath.Join(root, name), "needle\n")
	}
	var names, matches []string
	for offset := 0; ; {
		page, err := svc.List(&models.ListRequest{Limit: 2, Offset: offset})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			names = append(names, e.Name)
		}
		if !page.Truncated {
			break
		}
		if page.NextOffset <= offset {
			t.Fatal("non-advancing list")
		}
		offset = page.NextOffset
	}
	for offset := 0; ; {
		page, err := svc.Search(&models.SearchRequest{Root: ".", Pattern: "needle", MaxResults: 2, Offset: offset})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range page.Matches {
			matches = append(matches, m.Path)
		}
		if !page.Truncated {
			break
		}
		if page.NextOffset <= offset {
			t.Fatal("non-advancing search")
		}
		offset = page.NextOffset
	}
	if !slices.Equal(want, names) || !slices.Equal(want, matches) {
		t.Fatalf("list=%v search=%v", names, matches)
	}
	writeFile(t, filepath.Join(root, "large"), strings.Repeat("x", 200000))
	r, err := svc.Search(&models.SearchRequest{Root: ".", Include: []string{"large"}, Pattern: "x", MaxResults: 1})
	if err != nil || len(r.Matches) != 1 || !r.Matches[0].Preview || r.Matches[0].Line != 1 || r.Truncated {
		t.Fatalf("single long hit: %v", err)
	}
}
