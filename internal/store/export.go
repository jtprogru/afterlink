package store

import (
	"bufio"
	"io"

	"github.com/jtprogru/afterlink/internal/source"
)

// ExportArticleRows читает id, adapter, external_key и url по seq. Строки закрывает вызывающий.
func ExportArticleRows(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}, w io.Writer) (int, error) {
	out := bufio.NewWriter(w)
	n := 0
	for rows.Next() {
		var id source.ArticleID
		var addr source.Address
		if err := rows.Scan(&id, &addr.Adapter, &addr.ExternalKey, &addr.URL); err != nil {
			return 0, err
		}
		if !validCardAddress(id, addr) {
			return 0, ErrConflict
		}
		if _, err := out.WriteString(addr.URL + "\n"); err != nil {
			return 0, err
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return n, out.Flush()
}
