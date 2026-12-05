package website

import (
	"bytes"
	"errors"
	"io"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

var doubleNameID = regexp.MustCompile(`(?i)^<meta\s+name\s*=\s*["']appid["']\s+name\s*=\s*["']([^"']+)["']\s*/?>$`)

var ValidID = regexp.MustCompile(`^[a-z]+(-[a-z]+)*-[a-z0-9]{6,8}$`)

// [warning] preserve original HTML bytes when adding the ID to a user's source file.
func AppID(source []byte) (id string, insert int, err error) {
	z := html.NewTokenizer(bytes.NewReader(source))
	pos := 0
	for {
		kind := z.Next()
		pos += len(z.Raw())
		switch kind {
		case html.ErrorToken:
			if err = z.Err(); err == io.EOF {
				err = nil
			}
			return
		case html.DoctypeToken:
			if insert == 0 {
				insert = pos
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tag := z.Token()
			switch tag.Data {
			case "head":
				insert = pos
			case "meta":
				var name, content string
				for _, a := range tag.Attr {
					switch a.Key {
					case "name":
						name = a.Val
					case "content":
						content = a.Val
					}
				}
				if strings.EqualFold(name, "appid") {
					if content == "" {
						if m := doubleNameID.FindSubmatch(z.Raw()); m != nil {
							content = string(m[1])
						}
					}
					if id != "" || len(content) > 63 || !ValidID.MatchString(content) {
						return "", 0, errors.New("invalid or duplicate appid in index.html")
					}
					id = content
				}
			}
		}
	}
}
