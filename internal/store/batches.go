package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/jtprogru/afterlink/internal/source"
)

type BatchArticle struct {
	ArticleID        source.ArticleID
	Seq, FailedJobID int64
	Title            string
}

type BatchPreview struct {
	Count, Requests, Missing   int64
	Busy, Check, Failed, Saved int
	Mixed                      bool
	Fingerprint                string
	Retries                    []BatchArticle
	Waiting                    []BatchArticle
	Cursor                     int64
}

// BatchCandidates читает строки по возрастанию seq. Строки закрывает вызывающий.
func BatchCandidates(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}, after, limit int64) (BatchPreview, error) {
	p := BatchPreview{Cursor: after}
	fingerprint := sha256.New()
	var domain string
	for rows.Next() {
		var a BatchArticle
		var adapter, category string
		var busy, failed bool
		var htmlID int64
		if err := rows.Scan(&a.ArticleID, &a.Seq, &adapter, &htmlID, &busy, &category, &failed, &a.FailedJobID, &a.Title); err != nil {
			return p, err
		}
		if limit == 0 || p.Count < limit {
			p.Cursor = a.Seq
		}
		switch {
		case busy:
			p.Busy++
		case category == "check":
			p.Check++
		case category == "missing":
			p.Missing++
		case failed:
			p.Failed++
			if a.FailedJobID != 0 {
				p.Retries = append(p.Retries, a)
			}
		case category == "saved":
			p.Saved++
		case limit == 0 || p.Count < limit:
			p.Count++
			p.Waiting = append(p.Waiting, a)
			if _, err := fmt.Fprintf(fingerprint, "process:%s:%d:%d\n", a.ArticleID, a.Seq, htmlID); err != nil {
				return p, err
			}
			if htmlID == 0 {
				p.Requests++
				if domain != "" && domain != adapter {
					p.Mixed = true
				}
				domain = adapter
			}
		}
	}
	p.Fingerprint = hex.EncodeToString(fingerprint.Sum(nil))
	return p, rows.Err()
}

func (p BatchPreview) SelectedRetries(selected map[source.ArticleID]int64) ([]BatchArticle, error) {
	if len(selected) == 0 {
		return nil, ErrInvalid
	}
	var retry []BatchArticle
	for _, a := range p.Retries {
		if selected[a.ArticleID] == a.FailedJobID {
			retry = append(retry, a)
		}
	}
	if len(retry) != len(selected) {
		return nil, ErrConflict
	}
	return retry, nil
}
