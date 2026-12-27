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

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/worker"
)

func TestSiteFilter(t *testing.T) {
	s, db := coreServer(t)
	ctx := t.Context()
	var addresses []source.Address
	var sites []string
	for i := 0; i <= 100; i++ {
		a, err := source.Resolve(fmt.Sprintf("https://notes-%03d.example/post", i))
		if err != nil {
			t.Fatal(err)
		}
		addresses = append(addresses, a)
		sites = append(sites, a.Adapter)
	}
	last := addresses[100]
	slices.Reverse(addresses)
	if _, err := db.AddArticles(ctx, addresses, 1); err != nil {
		t.Fatal(err)
	}
	get := func(path string, status int) string {
		t.Helper()
		return coreResponse(t, s, coreRequest("GET", path, nil), status).Body.String()
	}
	for _, path := range []string{"/catalog", "/search"} {
		get(path+"?site=other.test", 422)
		get("/api/ui/v1"+path+"?site=other.test", 422)
		for _, site := range []string{"", last.Adapter} {
			want := sites[:100]
			if site != "" {
				want = sites
			}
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
	raw := `<link rel="canonical" href="/post"><meta property="og:type" content="article"><article><h1>Текст</h1>` + strings.Repeat(`<p>`+strings.Repeat("Проверка фрагмента. ", 8)+`</p>`, 2) + `</article>`
	h, err := archive.Put(ctx, db.Dir, last.ArticleID(), "html", "manual", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnqueueBrowser(ctx, h, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.New(db, s.client).Once(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := search.Rebuild(ctx, db); err != nil {
		t.Fatal(err)
	}
	query := "/search?q=" + url.QueryEscape("фрагмента") + "&site=" + last.Adapter
	body := get(query, 200)
	link := regexp.MustCompile(`href="(/search/[^" ]+/blocks/[^" ]+)"`).FindStringSubmatch(body)
	if len(link) != 2 || !strings.Contains(get(html.UnescapeString(link[1]), 200), `href="`+html.EscapeString(query)+`"`) {
		t.Fatal("потерян возврат из фрагмента на последний сайт")
	}
	if !strings.Contains(get("/api/ui/v1"+query, 200), `"Original":"`+last.URL+`"`) {
		t.Fatal("нет оригинала в результатах поиска")
	}
}
