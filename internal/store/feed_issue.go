package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/jtprogru/afterlink/internal/source"
)

type FeedCandidate struct {
	Key, Identity, Digest, URL string
	Address                    source.Address
	Meta                       source.Metadata
	Matches                    []FeedScope
}

type FeedIssue struct {
	ImportCurrent                bool // Явный импорт выпуска прямой подписки, включая ранее замеченные ссылки.
	Format, ETag, Modified       string
	Candidates                   []FeedCandidate
	Read, Invalid, Outside       int
	Unsupported, UnsupportedBase int
}

// FeedSummary — итог принятого выпуска. Счётчики Outside и Baseline применимы только к подпискам на раздел.
type FeedSummary struct {
	NotModified, Scoped                                     bool
	Read, Duplicates, Invalid, UnsupportedBase, Unsupported int
	Outside, Baseline, Old, Added, Library, Links           int
}

func (i FeedIssue) Summary() FeedSummary {
	return FeedSummary{NotModified: i.Format == "", Read: i.Read, Invalid: i.Invalid, UnsupportedBase: i.UnsupportedBase, Unsupported: i.Unsupported}
}

func (s FeedSummary) String() string {
	if s.NotModified {
		return "304: без изменений"
	}
	if s.Scoped {
		return fmt.Sprintf("Записей: %d; повторы: %d; неверные: %d; неподдерживаемая база: %d; вне области: %d; нет адаптера: %d; граница: %d; старые: %d; новые: %d; в библиотеке: %d; связи: %d", s.Read, s.Duplicates, s.Invalid, s.UnsupportedBase, s.Outside, s.Unsupported, s.Baseline, s.Old, s.Added, s.Library, s.Links)
	}
	return fmt.Sprintf("Записей: %d; повторы: %d; неверные: %d; неподдерживаемая база: %d; нет адаптера: %d; старые: %d; новые: %d; в библиотеке: %d; связи: %d", s.Read, s.Duplicates, s.Invalid, s.UnsupportedBase, s.Unsupported, s.Old, s.Added, s.Library, s.Links)
}

func identityDigest(identity string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
}

// ValidateIdentity сверяет ключи выпуска до записи.
func (item FeedCandidate) ValidateIdentity() error {
	if item.Digest != identityDigest(item.Identity) || item.Key == "" {
		return ErrInvalid
	}
	if strings.HasPrefix(item.Key, "link:") && item.Key != "link:"+item.Digest {
		return ErrConflict
	}
	a, err := source.Resolve(item.URL)
	if err != nil {
		if !errors.Is(err, source.ErrUnsupported) || item.Identity != "url:"+item.URL || item.Address != (source.Address{}) {
			return ErrInvalid
		}
	} else if a != item.Address || item.Identity != ArticleIdentity(a) || a.IsGeneric() && item.URL != a.URL {
		return ErrConflict
	}
	return nil
}
