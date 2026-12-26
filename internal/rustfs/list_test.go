package rustfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func listPage(count int, contents, next string) string {
	page := fmt.Sprintf("<ListBucketResult><Name>afterlink-test</Name><KeyCount>%d</KeyCount><MaxKeys>500</MaxKeys><IsTruncated>%t</IsTruncated>", count, next != "")
	if next != "" {
		page += "<NextContinuationToken>" + next + "</NextContinuationToken>"
	}
	return page + contents + "</ListBucketResult>"
}

func listObject(key string, size int64) string {
	return fmt.Sprintf("<Contents><Key>%s</Key><Size>%d</Size></Contents>", key, size)
}

func TestList(t *testing.T) {
	var first strings.Builder
	var want []string
	for i := range 500 {
		key := fmt.Sprintf("objects/%03d", i)
		first.WriteString(listObject(key, int64(i)))
		want = append(want, key+":"+strconv.Itoa(i))
	}
	want = append(want, "post/ +%2F&:0", "чужой/:4294967296")
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || strings.TrimSuffix(r.URL.Path, "/") != "/afterlink-test" || q.Get("list-type") != "2" || q.Get("max-keys") != "500" || q.Has("prefix") || q.Has("delimiter") || q.Has("start-after") {
			t.Error("expected unfiltered ListObjectsV2 with MaxKeys=500")
		}
		switch q.Get("continuation-token") {
		case "":
			if q.Has("continuation-token") {
				t.Error("unexpected initial token")
			}
			_, _ = io.WriteString(w, listPage(500, first.String(), "a+/="))
		case "a+/=":
			_, _ = io.WriteString(w, listPage(1, listObject("post/ +%2F&amp;", 0), "b"))
		case "b":
			_, _ = io.WriteString(w, listPage(1, listObject("чужой/", 1<<32), ""))
		default:
			t.Error("unexpected continuation token")
		}
	})
	var got []string
	err := c.List(t.Context(), func(key string, size int64) error {
		got = append(got, fmt.Sprintf("%s:%d", key, size))
		return nil
	})
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("visited %d objects, want %d in order: %v", len(got), len(want), err)
	}
}

func TestListEmpty(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, listPage(0, "", ""))
	})
	if err := c.List(t.Context(), func(string, int64) error { t.Fatal("unexpected object"); return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestListRejectsInvalidPage(t *testing.T) {
	one := listObject("d", 1)
	last := listPage(1, one, "")
	more := listPage(1, one, "next")
	var oversized strings.Builder
	for i := range 501 {
		oversized.WriteString(listObject(fmt.Sprintf("d%03d", i), 1))
	}
	for name, page := range map[string]string{
		"bucket":              strings.ReplaceAll(last, "afterlink-test", "other"),
		"missing count":       strings.ReplaceAll(last, "<KeyCount>1</KeyCount>", ""),
		"wrong count":         listPage(0, one, ""),
		"too many":            listPage(501, oversized.String(), ""),
		"missing flag":        strings.ReplaceAll(last, "<IsTruncated>false</IsTruncated>", ""),
		"prefixes":            listPage(1, one+"<CommonPrefixes><Prefix>p/</Prefix></CommonPrefixes>", ""),
		"filtered":            listPage(1, "<Prefix>d</Prefix>"+one, ""),
		"wrong token echo":    listPage(1, "<ContinuationToken>first</ContinuationToken>"+one, ""),
		"wrong limit":         strings.ReplaceAll(last, "500", "1"),
		"missing key":         listPage(1, "<Contents><Size>1</Size></Contents>", ""),
		"missing size":        listPage(1, "<Contents><Key>d</Key></Contents>", ""),
		"negative size":       listPage(1, listObject("d", -1), ""),
		"duplicate":           listPage(2, one+one, ""),
		"descending":          listPage(2, listObject("e", 1)+one, ""),
		"boundary duplicate":  listPage(1, listObject("b", 1), ""),
		"boundary descending": listPage(1, listObject("a", 1), ""),
		"empty truncated":     listPage(0, "", "next"),
		"empty continuation":  listPage(0, "", ""),
		"missing token":       strings.ReplaceAll(more, "<NextContinuationToken>next</NextContinuationToken>", ""),
		"empty token":         strings.ReplaceAll(more, "next", ""),
		"unexpected token":    strings.ReplaceAll(more, "true", "false"),
		"repeated token":      listPage(1, one, "second"),
		"token cycle":         listPage(1, one, "first"),
		"incomplete XML":      strings.TrimSuffix(last, "</ListBucketResult>"),
		"interrupted HTTP":    last,
	} {
		t.Run(name, func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("continuation-token") {
				case "":
					_, _ = io.WriteString(w, listPage(1, listObject("a", 1), "first"))
				case "first":
					_, _ = io.WriteString(w, listPage(1, listObject("b", 2), "second"))
				case "second":
					if name == "interrupted HTTP" {
						w.Header().Set("Content-Length", strconv.Itoa(len(page)+1))
					}
					_, _ = io.WriteString(w, page)
				default:
					t.Error("unexpected request")
				}
			})
			visits := 0
			err := c.List(t.Context(), func(string, int64) error { visits++; return nil })
			if err != ErrUnavailable || visits != 2 {
				t.Fatalf("visits=%d err=%v", visits, err)
			}
		})
	}
}

func TestListStops(t *testing.T) {
	stop := errors.New("stop")
	for _, want := range []error{stop, context.Canceled} {
		t.Run(want.Error(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Has("continuation-token") {
					t.Error("unexpected next request")
				}
				_, _ = io.WriteString(w, listPage(2, listObject("a", 1)+listObject("b", 2), "next"))
			})
			visits := 0
			err := c.List(ctx, func(string, int64) error {
				visits++
				if want == context.Canceled {
					cancel()
					return nil
				}
				return stop
			})
			if err != want || visits != 1 {
				t.Fatalf("visits=%d err=%v", visits, err)
			}
		})
	}
}
