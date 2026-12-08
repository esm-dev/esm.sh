package server

import "github.com/esm-dev/esm.sh/internal/mime"

func getContentType(filename string) string { return mime.GetContentType(filename) }
func isLicenseFile(filename string) bool    { return mime.IsLicenseFile(filename) }
