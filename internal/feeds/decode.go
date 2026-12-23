// Package feeds handles explicit, bounded polls of public RSS and Atom feeds.
package feeds

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
)

const atomNS = "http://www.w3.org/2005/Atom"
const dcNS = "http://purl.org/dc/elements/1.1/"

var errXML = errors.New("неверный формат или превышен лимит XML")
var declaration = regexp.MustCompile(`^\s*version\s*=\s*(?:"1\.0"|'1\.0')(?:\s+encoding\s*=\s*(?i:"utf-8"|'utf-8'))?(?:\s+standalone\s*=\s*(?:"yes"|'yes'|"no"|'no'))?\s*$`)

type Issue struct {
	Format  string
	Items   []Item
	Invalid int
}

type Item struct{ Key, Link, Title, Author, PublishedAt string }

type entry struct {
	Item
	depth   int
	invalid bool
	field   string
	limit   int
	value   strings.Builder
}

func (e *entry) link(s string) {
	if s != "" && e.Link != "" && e.Link != s {
		e.invalid = true
	}
	if s != "" {
		e.Link = s
	}
}

func attribute(el xml.StartElement, key string) string {
	for _, a := range el.Attr {
		if a.Name.Space == "" && a.Name.Local == key {
			return a.Value
		}
	}
	return ""
}

func (e *entry) start(el xml.StartElement, path []xml.Name, atom bool) {
	n := el.Name
	d := len(path) - e.depth
	if e.field != "" {
		e.invalid = true
		return
	}
	if atom && d == 2 && path[e.depth] == (xml.Name{Space: atomNS, Local: "author"}) && n == (xml.Name{Space: atomNS, Local: "name"}) {
		e.field = "author"
		e.limit = 1024
		return
	}
	if d != 1 {
		return
	}
	if !atom && n == (xml.Name{Space: dcNS, Local: "creator"}) {
		e.field = "creator"
		e.limit = 1024
		return
	}
	if (atom && n.Space != atomNS) || (!atom && n.Space != "") {
		return
	}
	switch {
	case n.Local == "title":
		e.limit = 4096
	case atom && n.Local == "link":
		rel, typ := attribute(el, "rel"), attribute(el, "type")
		if (rel == "" || rel == "alternate") && (typ == "" || strings.EqualFold(typ, "text/html")) {
			e.link(strings.TrimSpace(attribute(el, "href")))
		}
		return
	case !atom && n.Local == "link":
		e.limit = 8192
	case !atom && n.Local == "author":
		e.limit = 1024
	case atom && n.Local == "id" || !atom && n.Local == "guid":
		e.limit = 2048
	case atom && n.Local == "published" || !atom && n.Local == "pubDate":
		e.limit = 128
	default:
		return
	}
	e.field = n.Local
}

func (e *entry) end() {
	text := strings.TrimSpace(e.value.String())
	switch e.field {
	case "title":
		e.Title = text
	case "id", "guid":
		if e.Key != "" && e.Key != text {
			e.invalid = true
		}
		e.Key = text
	case "author", "creator":
		if e.Author == "" || e.field == "creator" {
			e.Author = text
		}
	case "link":
		e.link(text)
	case "published":
		if d, err := time.Parse(time.RFC3339, text); err == nil {
			e.PublishedAt = d.Format(time.RFC3339Nano)
		}
	case "pubDate":
		for _, layout := range []string{time.RFC1123Z, "Mon, 2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04:05 -0700", time.RFC1123, "Mon, 2 Jan 2006 15:04:05 MST", "2 Jan 2006 15:04:05 MST"} {
			if d, err := time.Parse(layout, text); err == nil {
				zone, _ := d.Zone()
				if strings.HasSuffix(layout, "-0700") || zone == "GMT" || zone == "UTC" {
					e.PublishedAt = d.Format(time.RFC3339)
					break
				}
			}
		}
	}
	e.field = ""
	e.value.Reset()
}

// Decode visits even discarded subtrees so that extensions cannot bypass the limits.
func Decode(data []byte) (Issue, error) {
	if len(data) > 5<<20 {
		return Issue{}, errXML
	}
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})))
	var issue Issue
	var path []xml.Name
	var item *entry
	var channel, atom bool
	count := 0
	for {
		pos := dec.InputOffset()
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Issue{}, errXML
		}
		switch el := tok.(type) {
		case xml.Directive:
			return Issue{}, errXML
		case xml.ProcInst:
			if pos != 0 || el.Target != "xml" || !declaration.Match(el.Inst) {
				return Issue{}, errXML
			}
		case xml.StartElement:
			count++
			path = append(path, el.Name)
			depth := len(path)
			if depth > 64 || count > 100000 || len(el.Attr) > 64 {
				return Issue{}, errXML
			}
			if depth == 1 {
				if count != 1 {
					return Issue{}, errXML
				}
				switch el.Name {
				case xml.Name{Local: "rss"}:
					if attribute(el, "version") != "2.0" {
						return Issue{}, errXML
					}
					issue.Format = "RSS"
				case xml.Name{Space: atomNS, Local: "feed"}:
					atom = true
					issue.Format = "Atom"
				default:
					return Issue{}, errXML
				}
			}
			if !atom && depth == 2 && el.Name == (xml.Name{Local: "channel"}) {
				if channel {
					return Issue{}, errXML
				}
				channel = true
			}
			if atom && depth == 2 && el.Name == (xml.Name{Space: atomNS, Local: "entry"}) || !atom && depth == 3 && path[1] == (xml.Name{Local: "channel"}) && el.Name == (xml.Name{Local: "item"}) {
				if len(issue.Items)+issue.Invalid >= 1000 {
					return Issue{}, errXML
				}
				item = &entry{depth: depth}
			}
			attrs := make(map[xml.Name]bool, len(el.Attr))
			for _, a := range el.Attr {
				if len(a.Value) > 8192 || len(a.Name.Local) > 256 || attrs[a.Name] {
					return Issue{}, errXML
				}
				attrs[a.Name] = true
				if a.Name == (xml.Name{Space: "http://www.w3.org/XML/1998/namespace", Local: "base"}) {
					if item == nil {
						return Issue{}, errXML
					}
					item.invalid = true
				}
			}
			if item != nil {
				item.start(el, path, atom)
			}
		case xml.CharData:
			if len(path) == 0 && len(bytes.TrimSpace(el)) != 0 {
				return Issue{}, errXML
			}
			if item != nil && item.field != "" {
				if item.value.Len()+len(el) > item.limit {
					return Issue{}, errXML
				}
				item.value.Write(el)
			}
		case xml.EndElement:
			if item != nil {
				if len(path) == item.depth {
					if item.invalid || item.Link == "" {
						issue.Invalid++
					} else {
						issue.Items = append(issue.Items, item.Item)
					}
					item = nil
				} else if item.field != "" {
					item.end()
				}
			}
			path = path[:len(path)-1]
		}
	}
	if len(path) != 0 || (!atom && !channel) || len(issue.Items) == 0 && issue.Invalid != 0 {
		return Issue{}, errXML
	}
	return issue, nil
}
