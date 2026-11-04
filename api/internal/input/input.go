// Package input turns what a user submits (pasted text, .torrent files, text
// files listing magnets or links) into validated entries.
package input

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

type Kind string

const (
	KindMagnet  Kind = "magnet"
	KindTorrent Kind = "torrent"
	KindLink    Kind = "link"
)

const (
	MaxTorrentSize  = 5 << 20
	MaxTextFileSize = 1 << 20
)

// Entry is one thing to debrid. When Err is set the entry is rejected and
// the other fields describe what was submitted, for display only.
type Entry struct {
	Kind    Kind
	Source  string // magnet URI, link URL, or torrent file name
	Name    string // best-effort display name
	Key     string // identifies duplicates
	Torrent []byte // KindTorrent only
	Err     string
}

var btih = regexp.MustCompile(`(?i)^(?:[0-9a-f]{40}|[a-z2-7]{32})$`)

// ParseText splits free text on whitespace and classifies each token.
func ParseText(s string) []Entry {
	var out []Entry
	for tok := range strings.FieldsSeq(s) {
		out = append(out, parseToken(tok))
	}
	return out
}

func parseToken(tok string) Entry {
	e := Entry{Source: tok}
	lower := strings.ToLower(tok)
	switch {
	case strings.HasPrefix(lower, "magnet:"):
		e.Kind = KindMagnet
		q, err := url.ParseQuery(strings.TrimPrefix(tok[len("magnet:"):], "?"))
		if err != nil {
			e.Err = "invalid magnet URI"
			return e
		}
		hash := ""
		for _, xt := range q["xt"] {
			if h, ok := strings.CutPrefix(strings.ToLower(xt), "urn:btih:"); ok && btih.MatchString(h) {
				hash = h
			}
		}
		if hash == "" {
			e.Err = "magnet has no valid BitTorrent info hash (xt=urn:btih:…)"
			return e
		}
		e.Key = "btih:" + hash
		e.Name = q.Get("dn")
		if e.Name == "" {
			e.Name = hash
		}
	case strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://"):
		e.Kind = KindLink
		u, err := url.Parse(tok)
		if err != nil || u.Host == "" {
			e.Err = "invalid URL"
			return e
		}
		e.Key = "link:" + tok
		e.Name = path.Base(u.Path)
		if e.Name == "." || e.Name == "/" || e.Name == "" {
			e.Name = u.Host
		}
	default:
		e.Err = "not a magnet link or http(s) URL"
	}
	return e
}

// ParseFile classifies an uploaded file: .torrent files become one torrent
// entry; anything else must be UTF-8 text listing magnets and/or links.
func ParseFile(name string, data []byte) []Entry {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	if strings.EqualFold(path.Ext(name), ".torrent") {
		return []Entry{parseTorrent(name, data)}
	}
	if len(data) > MaxTextFileSize {
		return []Entry{{Source: name, Err: fmt.Sprintf("file too large (max %d MB)", MaxTextFileSize>>20)}}
	}
	if !utf8.Valid(data) {
		return []Entry{{Source: name, Err: "unsupported file: expected .torrent or a text file"}}
	}
	entries := ParseText(string(data))
	if len(entries) == 0 {
		return []Entry{{Source: name, Err: "file contains no magnets or links"}}
	}
	return entries
}

func parseTorrent(name string, data []byte) Entry {
	e := Entry{Kind: KindTorrent, Source: name, Name: strings.TrimSuffix(name, path.Ext(name))}
	switch {
	case len(data) == 0:
		e.Err = "empty file"
	case len(data) > MaxTorrentSize:
		e.Err = fmt.Sprintf("torrent too large (max %d MB)", MaxTorrentSize>>20)
	case data[0] != 'd' || data[len(data)-1] != 'e':
		e.Err = "not a valid .torrent file"
	default:
		sum := sha256.Sum256(data)
		e.Key = "torrent:" + hex.EncodeToString(sum[:])
		e.Torrent = data
	}
	return e
}
