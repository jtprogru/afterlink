package web

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestSiteFilter(t *testing.T) {
	s, db := catalogServer(t)
	r := &searchSpy{t: t}
	t.Cleanup(r.checkCalls)
	db.Reader = r
	var last source.Address
	var sites []string
	for i := 0; i <= 100; i++ {
		a, err := source.Resolve(fmt.Sprintf("https://notes-%03d.example/post", i))
		if err != nil {
			t.Fatal(err)
		}
		last = a
		db.snapshot.Articles = append(db.snapshot.Articles, store.LibraryRow{
			ID: a.ArticleID(), URL: a.URL, Adapter: a.Adapter, Seq: int64(101 - i), Status: "waiting",
		})
		sites = append(sites, a.Adapter)
	}
	var result search.Results
	var findErr error
	get := func(path string, status int) string {
		t.Helper()
		if strings.HasPrefix(strings.TrimPrefix(path, uiPrefix), "/search?") {
			r.expectFind(path, result, findErr)
		}
		return coreResponse(t, s, coreRequest("GET", path, nil), status).Body.String()
	}
	for _, path := range []string{"/catalog", "/search"} {
		findErr = store.ErrInvalid
		get(path+"?site=other.test", 422)
		get("/api/ui/v1"+path+"?site=other.test", 422)
		findErr = nil
		for _, site := range []string{"", last.Adapter} {
			want := sites[:100]
			if site != "" {
				want = sites
			}
			result = search.Results{Sites: want, Empty: true, Page: 1, Size: 25}
			query := path + "?site=" + site
			body := get(query, 200)
			if !strings.Contains(body, `list="sites"`) || strings.Contains(body, `<option value="`+last.Adapter+`"`) != (site != "") {
				t.Fatal("подсказки встроенной формы", query)
			}
			var reply struct {
				Data struct {
					Sites  []string
					Fields []catalogField
					Items  []uiCatalogItem
				}
			}
			if err := json.Unmarshal([]byte(get("/api/ui/v1"+query, 200)), &reply); err != nil {
				t.Fatal(err)
			}
			d := reply.Data
			if path == "/catalog" {
				if site != "" && (len(d.Items) != 1 || d.Items[0].Original != last.URL) {
					t.Fatal("выбор последнего сайта", d.Items)
				}
				for _, f := range d.Fields {
					if f.Key == "site" {
						for _, option := range f.Options {
							d.Sites = append(d.Sites, option.Value)
						}
					}
				}
			}
			if !slices.Equal(d.Sites, want) {
				t.Fatal(query, d.Sites)
			}
		}
	}
	result.Empty = false
	result.Documents = 1
	result.Hits = []search.Hit{{ID: last.ArticleID(), Site: last.Adapter, URL: last.URL, SnapshotID: 7, BlockNo: 2, Title: "Текст"}}
	query := "/search?q=" + url.QueryEscape("фрагмента") + "&site=" + last.Adapter
	body := get(query, 200)
	link := regexp.MustCompile(`href="(/search/[^" ]+/blocks/[^" ]+)"`).FindStringSubmatch(body)
	r.expectFragment(search.Evidence{ID: last.ArticleID(), SnapshotID: 7, Text: "Проверка фрагмента."}, 2, search.MapVersion, nil)
	if len(link) != 2 || !strings.Contains(get(html.UnescapeString(link[1]), 200), `href="`+html.EscapeString(query)+`"`) {
		t.Fatal("потерян возврат из фрагмента на последний сайт")
	}
	if !strings.Contains(get("/api/ui/v1"+query, 200), `"Original":"`+last.URL+`"`) {
		t.Fatal("нет оригинала в результатах поиска")
	}
}
