package oxide

import (
	"maps"
	"slices"
	"testing"
)

func TestScanCandidates(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   []string
	}{
		{`<p class="sm:hover:bg-[#abc]/80 text-(--brand)!"></p>`, []string{"--brand", "class", "sm:hover:bg-[#abc]/80", "text-(--brand)!"}},
		{`["flex",["italic","underline"]]`, []string{"flex", "italic", "underline"}},
		{`<button class:hidden={off}>`, []string{"class", "hidden"}},
		{`[&>[data-slot=icon]]:right-2.5 [mask:url('a.svg')]`, []string{"[&>[data-slot=icon]]:right-2.5", "[mask:url('a.svg')]"}},
		{`hover:_bad !flex! bg-red-500/20/20 bg-[red]-[blue]`, nil},
	} {
		got := map[string]struct{}{}
		ScanCandidates([]byte(tc.source), ".svelte", got)
		if !slices.Equal(slices.Sorted(maps.Keys(got)), tc.want) {
			t.Fatalf("%s: %v", tc.source, got)
		}
	}
}
