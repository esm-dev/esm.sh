package website

import (
	"bytes"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

var ValidName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// [warning] GitHub logins may contain hyphens, so a site name must not; otherwise `alice` + `bob-blog` takes `alice-bob` + `blog`.
var ValidSiteName = regexp.MustCompile(`^[a-z0-9]+$`)
var doubleNameID = regexp.MustCompile(`(?i)^<meta\s+name\s*=\s*["']appid["']\s+name\s*=\s*["']([^"']+)["']\s*/?>$`)

func ValidID(id string) bool {
	return len(id) <= 63 && strings.Contains(id, "-") && ValidName.MatchString(id)
}

type IndexHTML struct {
	AppID, LegacyAppID string
	hasHTML            bool
	insert             int
	metaStart, metaEnd int
}

func ParseIndexHTML(source []byte) (index IndexHTML, err error) {
	content := bytes.TrimPrefix(source, []byte("\xef\xbb\xbf"))
	pos := len(source) - len(content)
	index.insert = pos
	index.metaStart, index.metaEnd = len(source), len(source)
	z := html.NewTokenizer(bytes.NewReader(content))
	beforeRoot := true
	for {
		kind := z.Next()
		start := pos
		pos += len(z.Raw())
		if kind == html.ErrorToken {
			if z.Err() != io.EOF {
				err = z.Err()
			}
			return
		}
		if beforeRoot && (kind == html.CommentToken || kind == html.DoctypeToken || kind == html.TextToken && len(bytes.Trim(z.Raw(), " \t\n\f\r")) == 0) {
			index.insert = pos
			continue
		}
		first := beforeRoot
		beforeRoot = false
		if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
			continue
		}
		name, more := z.TagName()
		switch {
		case first && string(name) == "html":
			index.hasHTML = true
			index.insert = start + len("<html")
			for more {
				var key, val []byte
				key, val, more = z.TagAttr()
				if string(key) == "data-appid" {
					if !ValidID(string(val)) {
						return index, errors.New("invalid data-appid on <html>")
					}
					index.AppID = string(val)
					return
				}
			}
		case string(name) == "meta":
			var name, id string
			for more {
				var key, val []byte
				key, val, more = z.TagAttr()
				switch string(key) {
				case "name":
					name = string(val)
				case "content":
					id = string(val)
				}
			}
			if id == "" {
				if m := doubleNameID.FindSubmatch(source[start:pos]); m != nil {
					name, id = "appid", string(m[1])
				}
			}
			if strings.EqualFold(name, "appid") {
				if index.LegacyAppID != "" || !ValidID(id) {
					return index, errors.New("invalid or duplicate appid meta tag in index.html")
				}
				index.LegacyAppID = id
				index.metaStart, index.metaEnd = start, pos
			}
		}
	}
}

// [warning] preserve the original HTML bytes outside the app ID edits.
func (index IndexHTML) WithAppID(source []byte, id string) []byte {
	attr := ` data-appid="` + id + `"`
	if !index.hasHTML {
		attr = "<html" + attr + ">"
	}
	return slices.Concat(source[:index.insert], []byte(attr), source[index.insert:index.metaStart], source[index.metaEnd:])
}
