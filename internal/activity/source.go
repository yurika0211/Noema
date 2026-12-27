package activity

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	maxSource   = 4 << 20
	maxChapter  = 128 << 10
	maxChapters = 256
)

var errFormat = errors.New("unsupported or invalid resource")

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// A source indexes boundaries at consent time. Only chapter() can turn a
// selected span or spine member into text for the observer.
type source struct {
	spans   [][]byte
	members []*zip.File
	format  string
}

func index(format string, raw []byte) (source, error) {
	s := source{format: format}
	if len(raw) == 0 || len(raw) > maxSource {
		return s, errFormat
	}
	switch format {
	case "epub":
		members, err := spine(raw)
		s.members = members
		return s, err
	case "txt", "pdf-text", "html":
		if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
			return s, errFormat
		}
		s.spans = [][]byte{raw}
		if format != "html" {
			s.spans = bytes.SplitN(raw, []byte{'\f'}, maxChapters+1)
		}
		if len(s.spans) > maxChapters {
			return s, errFormat
		}
		for _, span := range s.spans {
			if len(span) > maxChapter || len(bytes.TrimSpace(span)) == 0 {
				return s, errFormat
			}
		}
		return s, nil
	default:
		return s, errFormat
	}
}

func (s source) count() int { return len(s.spans) + len(s.members) }

func (s source) chapter(pos int) (text, location string, err error) {
	if pos < 0 || pos >= s.count() {
		return "", "", errFormat
	}
	var data []byte
	switch s.format {
	case "epub":
		f := s.members[pos]
		data, err = member(f)
		if err != nil {
			return "", "", err
		}
		location = fmt.Sprintf("spine %d · %s", pos+1, f.Name)
	case "html":
		data = s.spans[pos]
		location = "HTML · 1"
	default:
		data = s.spans[pos]
		offset := 0
		for _, span := range s.spans[:pos] {
			offset += len(span) + 1
		}
		location = fmt.Sprintf("bytes [%d,%d)", offset, offset+len(data))
		if s.format == "pdf-text" {
			location = fmt.Sprintf("page %d · %s", pos+1, location)
		}
		return strings.TrimSpace(string(data)), location, nil
	}
	text, err = visibleText(data)
	return
}

// Parse a user-provided offline snapshot. Never render markup, resolve links,
// include scripts, or fetch styles, frames, images or external resources.
func visibleText(data []byte) (string, error) {
	if !utf8.Valid(data) {
		return "", errFormat
	}
	z := html.NewTokenizer(bytes.NewReader(data))
	var b strings.Builder
	var skip string
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			if z.Err() != io.EOF {
				return "", errFormat
			}
			break
		}
		if kind == html.TextToken && skip == "" {
			b.Write(z.Text())
			b.WriteByte(' ')
			continue
		}
		if kind != html.StartTagToken && kind != html.EndTagToken {
			continue
		}
		raw, _ := z.TagName()
		tag := string(raw)
		if kind == html.EndTagToken && tag == skip {
			skip = ""
		}
		if skip == "" && kind == html.StartTagToken {
			switch tag {
			case "script", "style", "template", "noscript", "title", "iframe", "nav", "svg":
				skip = tag
			}
		}
	}
	text := strings.Join(strings.Fields(b.String()), " ")
	if text == "" || len(text) > maxChapter {
		return "", errFormat
	}
	return text, nil
}

// Only the container and package are inflated to index an EPUB. No extraction
// to disk. Cap both metadata and each selected member, even for bad ZIP sizes.
func member(f *zip.File) ([]byte, error) {
	if f == nil || f.UncompressedSize64 > maxChapter || f.Flags&1 != 0 {
		return nil, errFormat
	}
	r, err := f.Open()
	if err != nil {
		return nil, errFormat
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, maxChapter+1))
	if err != nil || len(data) > maxChapter {
		return nil, errFormat
	}
	return data, nil
}

func spine(raw []byte) ([]*zip.File, error) {
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(z.File) > 2048 {
		return nil, errFormat
	}
	files := make(map[string]*zip.File, len(z.File))
	for _, f := range z.File {
		if !validPath(f.Name) || files[f.Name] != nil {
			return nil, errFormat
		}
		files[f.Name] = f
	}
	typ, err := member(files["mimetype"])
	if err != nil || string(typ) != "application/epub+zip" || files["META-INF/encryption.xml"] != nil {
		return nil, errFormat
	}
	var meta struct {
		Root struct {
			Path string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	data, err := member(files["META-INF/container.xml"])
	if err != nil || xml.Unmarshal(data, &meta) != nil {
		return nil, errFormat
	}
	var book struct {
		Items []struct {
			ID    string `xml:"id,attr"`
			Href  string `xml:"href,attr"`
			Media string `xml:"media-type,attr"`
		} `xml:"manifest>item"`
		Refs []struct {
			ID     string `xml:"idref,attr"`
			Linear string `xml:"linear,attr"`
		} `xml:"spine>itemref"`
	}
	data, err = member(files[meta.Root.Path])
	if err != nil || xml.Unmarshal(data, &book) != nil {
		return nil, errFormat
	}
	items := map[string]*zip.File{}
	for _, it := range book.Items {
		if it.Media != "application/xhtml+xml" {
			continue
		}
		name, err := url.PathUnescape(it.Href)
		if err != nil || !validPath(name) || items[it.ID] != nil || it.ID == "" {
			return nil, errFormat
		}
		items[it.ID] = files[path.Join(path.Dir(meta.Root.Path), name)]
	}
	var out []*zip.File
	seen := map[*zip.File]bool{}
	for _, ref := range book.Refs {
		if ref.Linear == "no" {
			continue
		}
		f := items[ref.ID]
		if f == nil || seen[f] || f.UncompressedSize64 > maxChapter || f.Flags&1 != 0 {
			return nil, errFormat
		}
		seen[f] = true
		out = append(out, f)
	}
	if len(out) == 0 || len(out) > maxChapters {
		return nil, errFormat
	}
	return out, nil
}

func validPath(name string) bool {
	return name != "" && len(name) <= 512 && !strings.HasPrefix(name, "/") &&
		!strings.ContainsAny(name, "\\:\x00") && !strings.Contains("/"+name+"/", "/../")
}
