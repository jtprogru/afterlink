//go:build slice && !pgapp

package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"golang.org/x/sys/unix"
)

func (f *installation) find(text string, snapshotID int64) url.Values {
	f.Helper()
	q := url.Values{"q": {`"` + text + `"`}, "site": {"habr.com"}, "subscription_id": {"2"}}
	r, err := search.Find(f.Context(), f.Store, q)
	check(f.T, err)
	if snapshotID == 0 {
		if len(r.Hits) != 0 {
			f.Fatal("найдена отсутствующая редакция")
		}
	} else if len(r.Hits) != 1 || r.Hits[0].ID != bID || r.Hits[0].SnapshotID != snapshotID || r.Hits[0].BlockNo == 0 {
		f.Fatal("нет единственного совпадения в теле нужной версии")
	}
	return q
}

func (f *installation) versions(b store.Snapshot) {
	ctx := f.Context()
	report, err := search.Rebuild(ctx, f.Store)
	check(f.T, err)
	f.Logf("rebuild: %s", report)
	query := f.find(oldPhrase, b.ID)
	path := "/search?" + query.Encode()
	results := f.get(path, 200)
	f.contains(results, "<mark>", "Проверить фрагмент")
	fragment := f.attribute(results, "a", "href", fmt.Sprintf("/search/%s/%d/blocks/", bID, b.ID), "")
	proof := f.get(fragment, 200)
	f.contains(proof, oldPhrase)
	back := f.attribute(proof, "a", "href", "/search?", "")
	target, err := url.Parse(back)
	check(f.T, err)
	for key := range query {
		if target.Query().Get(key) != query.Get(key) {
			f.Fatalf("потерян фильтр %s", key)
		}
	}
	reader := f.attribute(f.get(back, 200), "a", "href", bCard+"/read?", "")
	u, err := url.Parse(reader)
	check(f.T, err)
	if u.Query().Get("snapshot_id") != fmt.Sprint(b.ID) || u.Query().Get("return") == "" {
		f.Fatal("нет привязки читалки к выдаче")
	}
	local := f.get(reader, 200)
	f.contains(local, oldPhrase)
	card := f.attribute(local, "a", "href", bCard+"?", "")
	if returned := f.attribute(f.get(card, 200), "a", "href", "/search?", ""); returned != back {
		f.Fatal("при возврате из читалки через карточку изменились фильтры")
	}

	refuse := func() {
		f.ms.Add(7000)
		f.job(bCard, "refresh")
		f.once(response{url: bURL, status: 403})
	}
	refuse()
	f.expect(`SELECT current_snapshot_id=? AND has_error AND unavailable_since IS NOT NULL FROM library WHERE id=?`, b.ID, bID)
	f.contains(f.get(reader, 200), oldPhrase)
	const manual = "ручная редакция"
	f.upload(bCard, page("42", "Из браузера", manual, ""))
	f.once()
	f.job(bCard, "images")
	f.once()
	refuse()
	f.expect(`SELECT manual_pair AND unavailable_since IS NOT NULL AND NOT has_error AND retry_id=0 FROM library WHERE id=?`, bID)
	f.status(f.form(bCard+"/jobs", url.Values{"mode": {"retry"}}), 409)
	manualID := f.number(`SELECT current_snapshot_id FROM articles WHERE id=?`, bID)
	f.find(manual, manualID)
	f.find(oldPhrase, 0)
	f.get(fragment, 409)
	f.get(reader, 409)

	const replacement = "повтор преобразования"
	failed := f.timeoutConversion(page("42", "После сбоя", replacement, ""))
	f.expect(`SELECT current_snapshot_id=? AND unavailable_since IS NULL AND retry_id=? FROM library WHERE id=?`, manualID, failed, bID)
	refuse()
	f.expect(`SELECT retry_id=? AND has_error AND check_error='HTTP 403' FROM library WHERE id=?`, failed, bID)
	f.contains(f.get(bCard+"/read", 200), manual)
	targetJob := f.attribute(f.get(bCard, 200), "input", "value", "", "failed_job_id")
	if targetJob != fmt.Sprint(failed) {
		f.Fatal("повтор не указывает на сбой преобразования")
	}
	lock, err := os.Open(filepath.Join(f.Dir, "search.writer.lock"))
	check(f.T, err)
	defer func() { check(f.T, lock.Close()) }()
	check(f.T, unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	f.post(bCard+"/jobs", url.Values{"mode": {"retry"}, "failed_job_id": {targetJob}})
	f.once()
	check(f.T, unix.Flock(int(lock.Fd()), unix.LOCK_UN))
	f.expect(`SELECT status='saved' AND html_origin='auto' AND retry_id=0 AND check_error='HTTP 403' AND html_id=(SELECT html_id FROM jobs WHERE id=?) FROM library WHERE id=?`, failed, bID)
	f.expect(`SELECT state='succeeded' AND attempts=0 FROM jobs ORDER BY id DESC LIMIT 1`)
	f.contains(f.get(bCard+"/read", 200), replacement)
	f.find(manual, 0)
	f.find(replacement, 0)
	f.reconcile(replacement)

	const latest = "последняя редакция"
	f.upload(bCard, page("42", "Новый заголовок", latest, ""))
	exe, err := os.Executable()
	check(f.T, err)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSQLiteAfterlinkEndToEnd$")
	cmd.Dir = f.Dir
	cmd.Env = append(cmd.Environ(), interruptInstance+"="+f.InstanceID)
	out, err := cmd.CombinedOutput()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != interrupted {
		f.Fatalf("процесс не остановился после публикации: %v %s", err, out)
	}
	f.restart()
	f.contains(f.get(bCard+"/read", 200), latest)
	f.find(latest, 0)
	f.find(replacement, 0)
	f.reconcile(latest)
	f.find(oldPhrase, 0)
	f.get(fragment, 409)
	f.get(reader, 409)
}

// Истёк только срок преобразования после GET и контрольной точки, аренда задания ещё действует.
func (f *installation) timeoutConversion(body string) int64 {
	ctx, now := f.Context(), f.client.Now
	f.ms.Add(7000)
	f.job(bCard, "refresh")
	j, err := f.Claim(ctx, now)
	check(f.T, err)
	if j.ArticleID != bID || j.Operation != "refresh" {
		f.Fatal("неверный захват")
	}
	f.pending = []response{{url: bURL, status: 200, mime: "text/html", body: body}}
	resp, err := f.client.Get(ctx, httpclient.Request{
		Kind: "html", URL: j.Address.URL, Address: j.Address, Attempt: 1,
		Authorize: func(ctx context.Context, tx *sql.Tx, ms int64) error {
			return store.AuthorizeJob(ctx, tx, j, true, ms)
		},
	})
	check(f.T, err)
	f.consumed()
	d, err := source.Extract(ctx, j.Address, resp.Body)
	check(f.T, err)
	check(f.T, f.RecordCheck(ctx, j, "", false, now))
	h, err := archive.Put(ctx, f.Dir, j.ArticleID, "html", "auto", resp.Body)
	check(f.T, err)
	check(f.T, f.Checkpoint(ctx, &j, h, d.Meta, now))
	expired, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
	defer cancel()
	_, err = article.MarkdownDocument(expired, d.Body, d.Meta.Title, j.Address.URL, d.Meta.Complexity, d.Meta.Labels)
	if !errors.Is(err, context.DeadlineExceeded) {
		f.Fatal("ожидалось истечение срока преобразования", err)
	}
	check(f.T, f.Fail(ctx, j, "Истёк срок преобразования в Markdown", false, now))
	return j.ID
}

const interruptInstance = "AFTERLINK_E2E_INTERRUPT_INSTANCE"
const interrupted = 73

// Дочерний процесс завершается без Close на границе между Publish и search.Notify.
func commitWithoutNotify(t *testing.T, instance string) {
	dir, err := os.Getwd()
	check(t, err)
	if filepath.Base(dir) != rootName {
		t.Fatal("неверный каталог стенда")
	}
	ctx := t.Context()
	s, err := store.Open(ctx, dir, false)
	check(t, err)
	if s.InstanceID != instance {
		t.Fatal("чужая установка")
	}
	f := &installation{T: t, Store: s}
	ms := f.number(`SELECT updated_at FROM jobs WHERE state='queued' AND operation='browser'`)
	now := func() time.Time { return time.UnixMilli(ms) }
	j, err := f.Claim(ctx, now)
	check(f.T, err)
	if j.ArticleID != bID || j.Operation != "browser" {
		f.Fatal("нет новой редакции из браузера")
	}
	h, err := store.ArtifactByID(ctx, f.DB, j.ArticleID, j.HTMLID)
	check(f.T, err)
	raw, err := archive.ReadVerified(ctx, f.Dir, h)
	check(f.T, err)
	d, err := source.Extract(ctx, j.Address, raw)
	check(f.T, err)
	check(f.T, f.Checkpoint(ctx, &j, h, d.Meta, now))
	md, err := article.MarkdownDocument(ctx, d.Body, d.Meta.Title, j.Address.URL, d.Meta.Complexity, d.Meta.Labels)
	check(f.T, err)
	a, err := archive.Put(ctx, f.Dir, j.ArticleID, "md", "", md)
	check(f.T, err)
	check(f.T, f.Publish(ctx, j, a, d.Meta, "", now))
	os.Exit(interrupted)
}

func (f *installation) reconcile(text string) {
	f.Helper()
	id := f.number(`SELECT current_snapshot_id FROM articles WHERE id=?`, bID)
	for range 2 {
		report, err := search.Update(f.Context(), f.Store)
		check(f.T, err)
		f.Logf("update: %s", report)
		f.find(text, id)
	}
}

func (f *installation) history(a, b store.Snapshot) {
	ctx := f.Context()
	card := f.get(bCard, 200)
	f.contains(card, "Только HTML")
	old := fmt.Sprintf("%s/snapshots/%d", bCard, b.ID)
	reader := f.get(f.attribute(card, "a", "href", old+"/read", ""), 200)
	f.contains(reader, "Вторая статья", oldPhrase)
	for _, file := range []store.Artifact{b.HTML, b.MD} {
		data, err := archive.ReadVerified(ctx, f.Dir, file)
		check(f.T, err)
		link := f.attribute(card, "a", "href", old+"/files/"+file.Kind, "")
		if f.get(link, 200) != string(data) {
			f.Fatal("файл другой версии")
		}
	}
	asset := f.attribute(reader, "img", "src", old+"/assets/", "")
	var hash string
	check(f.T, f.DB.QueryRow(`SELECT url_hash FROM images WHERE html_id=?`, b.HTML.ID).Scan(&hash))
	img, _, err := store.JobImage(ctx, f.DB, store.Job{ArticleID: bID, HTMLID: b.HTML.ID}, hash)
	check(f.T, err)
	png, err := archive.ReadVerified(ctx, f.Dir, img)
	check(f.T, err)
	if f.get(asset, 200) != string(png) {
		f.Fatal("рисунок другой версии")
	}
	f.get(strings.Replace(asset, old, bCard, 1), 404)
	checkpoint := f.number(`SELECT id FROM snapshots WHERE article_id=? AND md_id IS NULL`, bID)
	onlyHTML := fmt.Sprintf("%s/snapshots/%d", bCard, checkpoint)
	f.contains(f.get(onlyHTML+"/read", 200), oldPhrase)
	f.get(onlyHTML+"/files/md", 404)
	f.get(fmt.Sprintf("%s/snapshots/%d/read", bCard, a.ID), 404)
	report, err := archive.Verify(ctx, f.Store)
	check(f.T, err)
	f.contains(report, "Проверено: 3", "Иллюстрации: 2")

	check(f.T, os.WriteFile(filepath.Join(f.Dir, b.MD.Key), []byte("сбой"), 0600))
	f.get(old+"/files/md", 409)
	f.contains(f.get(old+"/read", 200), oldPhrase)
	report, err = archive.Verify(ctx, f.Store)
	if err == nil {
		f.Fatal("пропущена порча истории")
	}
	f.contains(report, fmt.Sprintf("история №%d", b.ID))
	f.expect(`SELECT status='saved' FROM articles WHERE id=?`, bID)
	current, err := store.GetSnapshot(ctx, f.DB, bID, 0)
	check(f.T, err)
	check(f.T, os.WriteFile(filepath.Join(f.Dir, current.HTML.Key), []byte("сбой"), 0600))
	f.get(bCard+"/read", 409)
	f.get(bCard+"/files/html", 409)
	f.contains(f.get(bCard+"/files/md", 200), "последняя редакция")
	f.contains(f.get(old+"/read", 200), oldPhrase)
	f.expect(`SELECT status='check' FROM articles WHERE id=?`, bID)
	report, err = archive.Verify(ctx, f.Store)
	if err == nil {
		f.Fatal("пропущена порча текущего файла")
	}
	f.contains(report, fmt.Sprintf("текущая версия №%d", current.ID), fmt.Sprintf("история №%d", b.ID))

	for id := 1; id <= 5; id++ {
		f.subscription(id, "pause")
	}
	scheduleID := f.attribute(f.get("/processing", 200), "input", "value", "", "schedule_id")
	f.post("/processing/schedule/disable", url.Values{"schedule_id": {scheduleID}})
	f.ms.Add(3600000)
	check(f.T, feeds.PollDue(ctx, f.Store, f.client, io.Discard))
	index := filepath.Join(f.Dir, "search.sqlite3")
	check(f.T, os.Rename(index, index+".offline"))
	f.restart()
	dashboard := f.get("/", 200)
	f.contains(dashboard, "Что почитать?")
	suggestion := f.attribute(dashboard, "section", "data-suggestion", "", "")
	f.expect(`SELECT status='saved' AND html_id>0 AND md_id>0 FROM library WHERE id=?`, suggestion)
	f.get("/articles/"+suggestion+"/read", 200)
	f.contains(f.get("/collection?first="+suggestion, 200), suggestion)
	f.contains(f.get(bCard, 200), old+"/read", "Требует проверки")
	f.job("/articles/"+string(a.ArticleID), "rebuild")
	f.once()
	if _, err := os.Stat(index); !errors.Is(err, os.ErrNotExist) {
		f.Fatal("индекс создан неявно")
	}
	f.expect(`SELECT count(*)=6 FROM subscriptions WHERE state='paused'`)
	f.expect(`SELECT count(*)=3 AND max(seq)=3 FROM articles`)
	f.expect(`SELECT count(*)=11 FROM snapshots`)
	f.expect(`SELECT count(*)=14 AND sum(state='failed')=4 AND sum(state='cancelled')=1 AND sum(state='succeeded')=9 FROM jobs`)
}
