package oxide

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// Expected values are produced by the Rust extractor of Tailwind CSS v4.3.5.
func TestScanCandidates(t *testing.T) {
	for _, tc := range []struct {
		ext    string
		source string
		want   []string
	}{
		{".svelte", `<p class="sm:hover:bg-[#abc]/80 text-(--brand)!"></p>`, []string{"--brand", "class", "sm:hover:bg-[#abc]/80", "text-(--brand)!"}},
		{".svelte", `["flex",["italic","underline"]]`, []string{"flex", "italic", "underline"}},
		{".svelte", `<button class:hidden={off}>`, []string{"class", "hidden"}},
		{".svelte", `[&>[data-slot=icon]]:right-2.5 [mask:url('a.svg')]`, []string{"[&>[data-slot=icon]]:right-2.5", "[mask:url('a.svg')]"}},
		{".svelte", `hover:_bad !flex! bg-red-500/20/20 bg-[red]-[blue]`, nil},
		{".html", `[color:red!] [color: red]`, []string{"color", "red"}},
		{".html", `@ z! "@0red"`, nil},
		{".html", `[http://example.com]`, []string{"com"}},
		{".html", `not-[color:red]:flex in-[.a]:p-2.5/50`, []string{"in-[.a]:p-2.5/50", "not-[color:red]:flex"}},
		{".html", `<p class:x>{ a.b }</p>`, []string{"b"}},
		{".md", `<p class:x>{ a.b }</p>`, []string{"a", "b"}},
		{".md", `[--img:url(${x})] w-(--x,1px)`, []string{"--img", "--x", "w-(--x,1px)", "x"}},
		{".json", `{"a":["flex","p-2"],"b":"[color:red]"}`, []string{"[color:red]", "a", "b", "flex", "p-2"}},
	} {
		got := map[string]struct{}{}
		ScanCandidates([]byte(tc.source), tc.ext, got)
		if !slices.Equal(slices.Sorted(maps.Keys(got)), tc.want) {
			t.Fatalf("%s %s: %v", tc.ext, tc.source, slices.Sorted(maps.Keys(got)))
		}
	}
}

func TestScanCandidatesLongLine(t *testing.T) {
	// takes minutes without the scan window
	ScanCandidates([]byte(strings.Repeat("a-[", 200000)), ".html", map[string]struct{}{})
}
