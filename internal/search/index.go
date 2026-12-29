// Package search проверяет запросы, проекции и фрагменты опубликованного Markdown.
package search

import "errors"

const MapVersion = "1"

type fragmentError string

func (e fragmentError) Error() string { return string(e) }

var (
	ErrMissing           = errors.New("индекс ещё не построен")
	ErrDamaged           = errors.New("индекс повреждён")
	ErrUnavailable       = errors.New("индекс недоступен")
	ErrChanged     error = fragmentError("Редакция изменилась, повторите поиск")
	ErrFile        error = fragmentError("Не удалось подтвердить целостность фрагмента")
)

type Report struct {
	Total, WithoutMD, Unreadable, Extraction, Changed, Verified, Undated int
}

type Coverage struct {
	Report
	Completed  int64
	Documents  int
	Generation string
}
