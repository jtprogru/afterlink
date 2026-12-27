package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

var (
	ErrUnsafe    = errors.New("запрещённый адрес или небезопасное соединение")
	ErrResponse  = errors.New("недопустимый ответ сайта")
	ErrTransport = errors.New("ошибка сети при загрузке")
)

type Client struct {
	Store     *store.Store
	Policy    Policy
	Transport http.RoundTripper
	Now       func() time.Time
	Random    func(min, max int64) int64
}

// Gate атомарно проверяет допуск и резервирует группы. Сроки — Unix-миллисекунды.
// Extend сохраняет паузу после 429 даже при потере аренды.
type Gate interface {
	Reserve(ctx context.Context, groups []string, now func() int64, spacing int64) (until int64, err error)
	Extend(ctx context.Context, groups []string, until int64) error
}

type Request struct {
	Kind      string
	URL       string
	Address   source.Address
	Groups    []string
	Headers   http.Header
	Attempt   int
	Gate      Gate
	Authorize func(context.Context, *sql.Tx, int64) error
}

type Response struct {
	Status         int
	Body           []byte
	Headers        http.Header
	MIME           string
	Until, RetryAt int64
	Temporary      bool
	Sent           bool
}

// SaveRetry даёт владельцу время записать срок уже полученного ответа при остановке.
// Проверка аренды остаётся обязательной, саму отмену возвращаем вызывающему коду.
func SaveRetry(ctx context.Context, save func(context.Context) error) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := save(write); err != nil {
		return err
	}
	return ctx.Err()
}

func (c *Client) now() int64 {
	if c.Now != nil {
		return c.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func (r Request) prepare(ctx context.Context) (*http.Request, []string, error) {
	groups := []string{r.Address.Adapter}
	raw := r.URL
	validate := ValidateURL
	switch r.Kind {
	case "html":
		addr, err := source.Resolve(raw)
		if err != nil || !addr.SameArticle(r.Address) {
			return nil, nil, ErrUnsafe
		}
		raw = addr.URL
	case "img":
		if r.Address.IsGeneric() {
			if a, err := source.Resolve(r.Address.URL); err != nil || a != r.Address {
				return nil, nil, ErrUnsafe
			}
		}
		validate = func(raw string) (*url.URL, error) { return ValidateImageURL(r.Address, raw) }
	case "feed":
		groups = r.Groups
		validate = ValidateFeedURL
	case "blog":
		if r.Gate == nil || len(r.Groups) != 1 {
			return nil, nil, ErrUnsafe
		}
		groups = r.Groups
		validate = ValidateBlogURL
	default:
		return nil, nil, ErrUnsafe
	}
	u, err := validate(raw)
	if err != nil {
		return nil, nil, err
	}
	if r.Kind == "feed" || r.Kind == "blog" {
		delivery := u.Host
		for _, domain := range source.Domains() {
			if strings.HasSuffix(delivery, "."+domain) {
				delivery = domain
				break
			}
		}
		if !slices.Contains(groups, delivery) {
			return nil, nil, ErrUnsafe
		}
		for _, key := range groups {
			if !source.PublicHost(key) {
				return nil, nil, ErrUnsafe
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, nil, ErrUnsafe
	}
	req.Header.Set("User-Agent", "Afterlink")
	req.Header.Set("Accept", strings.Join(mediaTypes[r.Kind], ", "))
	req.Header.Set("Accept-Encoding", "identity")
	if r.Kind == "feed" {
		CopyValidators(req.Header, r.Headers, "If-None-Match", "If-Modified-Since")
	}
	return req, groups, nil
}

func (c *Client) reserve(ctx context.Context, r Request, groups []string) (int64, error) {
	if r.Gate != nil {
		return r.Gate.Reserve(ctx, groups, c.now, c.spacing())
	}
	var until int64
	err := c.Store.Write(ctx, func(tx *sql.Tx) error {
		now := c.now()
		var err error
		until, err = store.ReserveHTTPTx(ctx, tx, groups, now, now+c.spacing())
		if err != nil || until > 0 {
			return err
		}
		return r.Authorize(ctx, tx, now)
	})
	return until, err
}

// Get reserves before one GET. A positive Until with no status means no attempt was spent.
func (c *Client) Get(ctx context.Context, r Request) (result Response, err error) {
	start := time.Now()
	stage := "prepare"
	var out Response
	defer func() {
		// При ошибке чтения или Extend вызывающий получает ответ без статуса издателя.
		out.Temporary = out.Temporary || result.Temporary
		out.logOutbound(ctx, r.Kind, stage, err, time.Since(start))
	}()
	if r.Attempt < 1 || r.Attempt > c.Policy.MaxAttempts ||
		r.Gate == nil && (r.Authorize == nil || c.Store == nil) ||
		r.Gate != nil && r.Authorize != nil {
		return out, store.ErrInvalid
	}
	req, groups, err := r.prepare(ctx)
	if err != nil {
		return out, err
	}
	stage = "reserve"
	out.Until, err = c.reserve(ctx, r, groups)
	if err != nil || out.Until > 0 {
		return out, err
	}
	timeout, idle := c.Policy.Timeout, time.Duration(0)
	if r.Kind == "img" {
		timeout, idle = 30*time.Second, 15*time.Second
	}
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	transport := c.Transport
	if transport == nil {
		transport = newTransport(deadline, idle)
	}
	stage = "request"
	out.Sent = true
	resp, err := transport.RoundTrip(req.WithContext(deadline))
	if err == nil {
		out.Status = resp.StatusCode
		switch {
		case out.Status == 408 || out.Status == 429 || out.Status >= 500 && out.Status < 600:
			out.Temporary = true
			out.RetryAt = c.retryAt(c.now(), r.Attempt, resp.Header.Get("Retry-After"))
		case out.Status == 200 || r.Kind == "feed" && out.Status == 304:
			err = out.read(r.Kind, req.Header, resp)
		case r.Kind == "html" && out.Status >= 300 && out.Status < 400:
			if locations := resp.Header.Values("Location"); len(locations) == 1 {
				out.Headers = http.Header{"Location": locations}
			}
		}
	}
	if resp != nil && resp.Body != nil {
		// Only a 200 uses the body; closing a discarded body must not mask the status.
		if closeErr := resp.Body.Close(); err == nil && out.Status == 200 {
			err = closeErr
		}
	}
	if out.Status == 429 {
		// The limit belongs to the site, even when the owner of the response has gone away.
		save, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancelSave()
		var saveErr error
		if r.Gate != nil {
			saveErr = r.Gate.Extend(save, groups, out.RetryAt)
		} else {
			saveErr = c.Store.Write(save, func(tx *sql.Tx) error { return store.ExtendHTTPTx(save, tx, groups, out.RetryAt) })
		}
		if saveErr != nil {
			stage = "extend"
			return Response{Sent: true}, saveErr
		}
	}
	if ctx.Err() != nil {
		if out.Temporary {
			return out, ctx.Err()
		}
		return Response{Sent: true}, ctx.Err()
	}
	if err == nil && (deadline.Err() == nil || out.Status != 200) {
		return out, nil
	}
	if errors.Is(err, ErrResponse) {
		return Response{Sent: true}, ErrResponse
	}
	if errors.Is(err, ErrUnsafe) || errors.As(err, new(*tls.CertificateVerificationError)) ||
		errors.As(err, new(x509.UnknownAuthorityError)) || errors.As(err, new(x509.HostnameError)) ||
		errors.As(err, new(x509.CertificateInvalidError)) {
		return Response{Sent: true}, ErrUnsafe
	}
	return Response{Sent: true, Temporary: true, RetryAt: c.retryAt(c.now(), r.Attempt, "")}, ErrTransport
}

func (out *Response) logOutbound(ctx context.Context, kind, stage string, err error, elapsed time.Duration) {
	l := logging.From(ctx)
	if stage == "extend" {
		l.ErrorContext(ctx, "Не удалось продлить общую паузу после 429", "component", "httpclient", "event", "outbound.extend_failed",
			"stage", stage, "reason", outboundReason(err), "http_status", out.Status)
	}
	if !l.Enabled(ctx, slog.LevelDebug) {
		return
	}
	if _, ok := mediaTypes[kind]; !ok {
		kind = "unknown"
	}
	attrs := []slog.Attr{slog.String("component", "httpclient"), slog.String("event", "outbound.request"),
		slog.String("kind", kind), slog.Bool("sent", out.Sent), slog.Bool("temporary", out.Temporary), slog.Int64("duration_ms", elapsed.Milliseconds())}
	if out.Status != 0 {
		attrs = append(attrs, slog.Int("http_status", out.Status))
	}
	switch {
	case out.Status == 429:
		attrs = append(attrs, slog.String("reason", "rate_limit"))
	case err != nil:
		attrs = append(attrs, slog.String("stage", stage), slog.String("reason", outboundReason(err)))
	case out.Until > 0:
		attrs = append(attrs, slog.String("reason", "waiting_gate"))
	case out.Status >= 400:
		attrs = append(attrs, slog.String("reason", "http_status"))
	}
	l.LogAttrs(ctx, slog.LevelDebug, "Обработка внешнего запроса завершена", attrs...)
}

func outboundReason(err error) string {
	switch {
	case errors.Is(err, ErrUnsafe):
		return "unsafe"
	case errors.Is(err, ErrResponse):
		return "response"
	case errors.Is(err, ErrTransport):
		return "transport"
	case errors.Is(err, store.ErrInvalid):
		return "invalid"
	case errors.Is(err, store.ErrLease):
		return "lease_lost"
	case errors.Is(err, store.ErrBinding):
		return "binding"
	case errors.Is(err, store.ErrDatabase):
		return "database"
	case errors.Is(err, store.ErrBucket):
		return "bucket"
	case store.IsBusy(err):
		return "busy"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "unknown"
}
