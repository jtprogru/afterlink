package httpclient

import (
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var mediaTypes = map[string][]string{
	"html": {"text/html"},
	"blog": {"text/html"},
	"feed": {"application/rss+xml", "application/atom+xml", "application/xml", "text/xml"},
	"img":  {"image/png", "image/jpeg", "image/gif", "image/webp"},
}

var entityTag = regexp.MustCompile(`^(?:W/)?"[!#-~]*"$`)

// CopyValidators copies only valid conditional request or response headers.
func CopyValidators(dst, src http.Header, tag, date string) {
	if values := src.Values(tag); len(values) == 1 && len(values[0]) <= 1024 && entityTag.MatchString(values[0]) {
		dst.Set(tag, values[0])
	}
	if values := src.Values(date); len(values) == 1 && len(values[0]) <= 64 {
		if _, err := http.ParseTime(values[0]); err == nil {
			dst.Set(date, values[0])
		}
	}
}

func (out *Response) read(kind string, request http.Header, resp *http.Response) error {
	if enc := resp.Header.Values("Content-Encoding"); resp.Uncompressed || len(enc) > 1 || len(enc) == 1 && !strings.EqualFold(enc[0], "identity") {
		return ErrResponse
	}
	limit := int64(8 << 20)
	switch kind {
	case "blog":
		limit = 2 << 20
	case "feed":
		limit = 5 << 20
		out.Headers = make(http.Header)
		CopyValidators(out.Headers, resp.Header, "ETag", "Last-Modified")
		if out.Status == 304 {
			if request.Get("If-None-Match") == "" && request.Get("If-Modified-Since") == "" {
				return ErrResponse
			}
			return nil
		}
	}
	if resp.ContentLength > limit || len(resp.Header.Values("Content-Type")) != 1 || resp.Body == nil {
		return ErrResponse
	}
	typ, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !slices.Contains(mediaTypes[kind], typ) {
		return ErrResponse
	}
	if charset, ok := params["charset"]; ok && !strings.EqualFold(charset, "utf-8") {
		return ErrResponse
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > limit {
		return ErrResponse
	}
	if resp.ContentLength > 0 && int64(len(body)) != resp.ContentLength {
		return io.ErrUnexpectedEOF
	}
	if kind == "img" {
		if http.DetectContentType(body) != typ {
			return ErrResponse
		}
	} else if !utf8.Valid(body) {
		return ErrResponse
	}
	out.Body, out.MIME = body, typ
	return nil
}
