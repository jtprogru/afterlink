package store

import "errors"

var ErrImageChanged = errors.New("изображение отличается от зарезервированного")

// Publication identifies one durable operation and the lease authorizing this attempt.
type Publication struct {
	Operation, Token string
	JobID, BatchID   int64
}

// PageCheck описывает отказ после запроса оригинала, а не локальную ошибку или ожидание допуска.
type PageCheck struct {
	Message     string
	Unavailable bool
}

// Work carries the durable HTTP progress of a claimed download or image refill.
type Work struct {
	Publication
	ImagesOnly   bool
	LocalOnly    bool // Пересборка или незавершённая ручная копия из SQLite.
	Attempts     int
	RedirectURL  string
	RedirectHops int
}
