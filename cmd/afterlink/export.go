//go:build !pgapp

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

func export(ctx context.Context, s *store.Store, o options) (string, error) {
	var count, unknown int
	err := s.PublishExport(ctx, o.output, func(w io.Writer) error {
		if o.command == "export articles" {
			var err error
			count, err = s.ExportArticles(ctx, w)
			return err
		}
		feeds, err := s.ExportFeeds(ctx)
		if err != nil {
			return err
		}
		for _, f := range feeds {
			if _, err := httpclient.ValidateFeedURL(f.URL); err != nil {
				return err
			}
			if f.Format == nil || (*f.Format != "RSS" && *f.Format != "Atom") {
				f.Format = nil
				unknown++
			}
			if o.format == "" || f.Format != nil && strings.EqualFold(*f.Format, o.format) {
				feeds[count] = f
				count++
			}
		}
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		return enc.Encode(struct {
			Version int                `json:"version"`
			Feeds   []store.ExportFeed `json:"feeds"`
		}{1, feeds[:count]})
	})
	if err != nil {
		return "", err
	}
	if o.command == "export articles" {
		return fmt.Sprintf("articles=%d", count), nil
	}
	return fmt.Sprintf("feeds=%d unknown=%d", count, unknown), nil
}
