package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestAddArticlesTransaction(t *testing.T) {
	a, err := source.Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	id := a.ArticleID()
	lookup := pgStep{call: "row", contains: "FROM public.articles", args: []any{id, a.Adapter, a.ExternalKey}, err: pgx.ErrNoRows}
	insert := pgStep{call: "exec", contains: "INSERT INTO public.articles", args: []any{id, a.Adapter, a.ExternalKey, a.URL, "manual", source.Metadata{}, time.UnixMilli(20)}}
	discovery := pgStep{call: "row", contains: "FROM public.discoveries", args: []any{feeds.Digest(store.ArticleIdentity(a)), &id}, err: pgx.ErrNoRows}
	for _, name := range []string{"duplicate", "conflict", "commit"} {
		t.Run(name, func(t *testing.T) {
			second := lookup
			second.err, second.row = nil, []any{id, a.Adapter, a.ExternalKey, a.URL}
			steps := []pgStep{lookup, insert, discovery}
			var want error
			if name == "conflict" {
				second.row[0] = source.ArticleID("another")
				steps, want = append(steps, second, rollback()), store.ErrConflict
			} else {
				if name == "commit" {
					want = errors.New("отказ фиксации")
				}
				steps = append(steps, second, discovery, commit(want))
			}
			got, err := writeScript(t, steps...).AddArticles(t.Context(), []source.Address{a, a}, 20)
			if !errors.Is(err, want) || err != nil && got != nil || err == nil && (len(got) != 2 || got[0] != (store.ArticleAddition{ID: id, Inserted: true}) || got[1] != (store.ArticleAddition{ID: id})) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestGenericRedirectWait(t *testing.T) {
	a, err := source.Resolve("https://notes.example/post")
	if err != nil {
		t.Fatal(err)
	}
	j := Job{Operation: "download", Token: "lease"}
	for _, name := range []string{"redirect", "changed", "expired", "commit"} {
		t.Run(name, func(t *testing.T) {
			update := pgStep{call: "row", contains: "UPDATE public.jobs", args: []any{j.Operation, j.Token, int64(900), a.URL, 1}, row: []any{a.ArticleID(), a.URL}}
			var want error
			switch name {
			case "changed":
				update.row[1], want = a.URL+"/", store.ErrInvalid
			case "expired":
				update.err, want = pgx.ErrNoRows, store.ErrLease
			case "commit":
				want = errors.New("отказ фиксации")
			}
			steps := []pgStep{update, rollback()}
			if name == "redirect" || name == "commit" {
				steps[1] = pgStep{call: "exec", contains: "b.state='stopped'", args: []any{j.Operation}, tag: "UPDATE 1"}
				steps = append(steps, commit(want))
			}
			stopped, err := writeScript(t, steps...).DeferDownload(t.Context(), j, 900, a.URL, 1, nil)
			if !errors.Is(err, want) || stopped != (want == nil) {
				t.Fatal(stopped, err)
			}
		})
	}
}

func TestPageGateTransaction(t *testing.T) {
	j := Job{Operation: "download", Token: "lease"}
	for _, name := range []string{"wait", "expired", "reserve"} {
		t.Run(name, func(t *testing.T) {
			read := pgStep{call: "row", contains: "public.http_limits", args: []any{j.Operation, j.Token, "habr.com"}, row: []any{int64(0)}}
			renew := pgStep{call: "exec", contains: "UPDATE public.jobs", args: []any{j.Operation, j.Token, 2}, tag: "UPDATE 1"}
			var steps []pgStep
			var until int64
			var want error
			switch name {
			case "wait":
				until = 900
				read.row[0] = until
				steps = []pgStep{read, commit(nil)}
			case "expired":
				renew.tag, want = "UPDATE 0", store.ErrLease
				steps = []pgStep{read, renew, rollback()}
			case "reserve":
				steps = []pgStep{read, renew, {call: "exec", contains: "INSERT INTO public.http_limits", args: []any{"habr.com", int64(500)}}, commit(nil)}
			}
			gate := writeScript(t, steps...).PageGate(j, 2)
			got, err := gate.Reserve(t.Context(), []string{"habr.com"}, func() int64 { return 100 }, 400)
			if !errors.Is(err, want) || got != until {
				t.Fatal(got, err)
			}
		})
	}
}

func TestSnapshotHistory(t *testing.T) {
	id := source.Address{Adapter: "habr.com", ExternalKey: "42"}.ArticleID()
	h, err := archive.Describe(id, "html", "manual", []byte("<article>Текст</article>"))
	if err != nil {
		t.Fatal(err)
	}
	h.ID = 9
	title, author := "Правка", "Автор"
	for _, version := range []int64{0, 7, 8} {
		read := pgStep{call: "conn.row", contains: "public.checked_snapshots", args: []any{id, version}, row: []any{
			int64(7), time.UnixMilli(123), source.Metadata{Title: "Оригинал"}, &title, &author, (*source.Metadata)(nil),
			h.ID, h.Kind, h.Key, h.Size, h.SHA256, h.HTMLOrigin, int64(0), "", "", int64(0), "",
		}}
		if version == 8 {
			read.err = pgx.ErrNoRows
		}
		got, err := scripted(t, checkBindingStep(), readMarker(), read).Snapshot(t.Context(), id, version)
		if version == 8 {
			if !errors.Is(err, store.ErrNotFound) || got.ID != 0 {
				t.Fatal(got, err)
			}
			continue
		}
		if err != nil || got.ID != 7 || got.CreatedAt != 123 || got.HTML != h || got.MD.ID != 0 || version == 0 && got.Meta.Title != title || version == 7 && got.Meta.Title != "Оригинал" {
			t.Fatal(got, err)
		}
	}
}

func TestPublicationTransaction(t *testing.T) {
	id := source.Address{Adapter: "habr.com", ExternalKey: "42"}.ArticleID()
	html, md := []byte("<article>Текст</article>"), []byte("# Текст")
	h, err := archive.Describe(id, "html", "auto", html)
	if err != nil {
		t.Fatal(err)
	}
	m, err := archive.Describe(id, "md", "", md)
	if err != nil {
		t.Fatal(err)
	}
	j := Job{Operation: "refresh", Token: "lease"}
	artifact := func(a store.Artifact, n int64) pgStep {
		return pgStep{call: "row", contains: "INSERT INTO public.artifacts", args: []any{id, a.Kind, a.Key, a.Size, a.SHA256, a.HTMLOrigin}, row: []any{n}}
	}
	for _, name := range []string{"success", "outbox", "changed", "expired", "commit"} {
		t.Run(name, func(t *testing.T) {
			steps := []pgStep{checkBindingStep(), readMarker(),
				{call: "conn.row", contains: "FROM public.jobs", args: []any{j.Operation, j.Token}, row: []any{id, int64(0), int64(7), true, true, false, false, false, h.HTMLOrigin, int64(0), h.Key, h.Size, h.SHA256, "", m.Key, m.Size, m.SHA256}},
				{call: "open", args: []any{h.Key}, row: []any{html}}, {call: "open", args: []any{m.Key}, row: []any{md}},
				readMarker(), beginWrite(), lockLibrary(),
				{call: "row", contains: "FROM public.snapshots", args: []any{j.Operation}, err: pgx.ErrNoRows},
				artifact(h, 11), artifact(m, 12),
				{call: "row", contains: "INSERT INTO public.snapshots", args: []any{j.Operation, int64(11), int64(12)}, row: []any{int64(8)}},
			}
			outbox := pgStep{call: "exec", contains: "INSERT INTO public.outbox", args: []any{id, int64(8), int64(7)}, tag: "INSERT 0 1"}
			finish := pgStep{call: "exec", contains: "UPDATE public.jobs", args: []any{j.Operation, j.Token}, tag: "UPDATE 1"}
			var want error
			switch name {
			case "outbox":
				want = errors.New("отказ outbox")
				outbox.err = want
				steps = append(steps, outbox, rollback())
			case "changed":
				outbox.tag, want = "INSERT 0 0", store.ErrConflict
				steps = append(steps, outbox, rollback())
			case "expired":
				finish.tag, want = "UPDATE 0", store.ErrLease
				steps = append(steps, outbox, finish, rollback())
			default:
				if name == "commit" {
					want = errors.New("отказ фиксации")
				}
				steps = append(steps, outbox, finish, commit(want))
			}
			got, err := scripted(t, steps...).Publish(t.Context(), j)
			if !errors.Is(err, want) || err != nil && got != 0 || err == nil && got != 8 {
				t.Fatal(got, err)
			}
		})
	}
}
