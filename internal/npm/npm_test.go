package npm

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestOptionalPeers(t *testing.T) {
	var pkg PackageJSON
	err := json.Unmarshal([]byte(`{
		"peerDependencies": {"native": "1.0.0", "required": "1.0.0", "invalid": "1.0.0", "../escape": "1.0.0"},
		"peerDependenciesMeta": {"native": {"optional": true}, "required": {"optional": false}, "invalid": {"optional": "true"}, "../escape": {"optional": true}, "undeclared": {"optional": true}}
	}`), &pkg)
	if err != nil {
		t.Fatal(err)
	}
	if pkg.OptionalPeers.Len() != 1 || !pkg.OptionalPeers.Has("native") {
		t.Fatalf("optional peers = %v, want [native]", pkg.OptionalPeers.Values())
	}
}

func TestValidatePackageName(t *testing.T) {
	for _, name := range []string{"react", "lodash.merge", "@scope/package"} {
		if !ValidatePackageName(name) {
			t.Errorf("ValidatePackageName(%q) = false, want true", name)
		}
	}
	for _, name := range []string{".", "..", ".package", "@./package", "@../package", "@scope/.package", "../package"} {
		if ValidatePackageName(name) {
			t.Errorf("ValidatePackageName(%q) = true, want false", name)
		}
	}
}

func TestResolveDependencyVersionRejectsEscapingName(t *testing.T) {
	for _, version := range []string{
		"npm:../escape@1.0.0", "../../escape#v1.0.0", "npm:", "npm:foo/bar@1.0.0", "npm:@private/../react@18.2.0",
		"jsr:@luca", "jsr:luca/flag", "jsr:@luca/flag/../../react@1.0.0", "https://pkg.pr.new/a/../react@abc1234",
	} {
		if _, err := ResolveDependencyVersion(version); err == nil {
			t.Errorf("ResolveDependencyVersion(%q) returned no error", version)
		}
	}

	for version, want := range map[string]Package{
		"npm:@scope/pkg@^1.0.0":                         {Name: "@scope/pkg", Version: "^1.0.0"},
		"jsr:@luca/flag@0.0.1":                          {Name: "@jsr/luca__flag", Version: "0.0.1"},
		"https://pkg.pr.new/owner/repo/@scope/pkg@abc1": {Name: "owner/repo/@scope/pkg", Version: "abc1", PkgPrNew: true},
		"esm-dev/.github#main":                          {Name: "esm-dev/.github", Version: "main", Github: true},
		"github:owner/repo#semver:^1.2.0":               {Name: "owner/repo", Version: "semver%3A%5E1.2.0", Github: true},
	} {
		if got, err := ResolveDependencyVersion(version); err != nil || got != want {
			t.Errorf("ResolveDependencyVersion(%q) = %+v, %v; want %+v", version, got, err, want)
		}
	}

	pkg, err := ResolveDependencyVersion("git+ssh://git@github.com/esm-dev/esm.sh.git#v1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Name != "esm-dev/esm.sh" {
		t.Fatalf("resolved package name = %q, want %q", pkg.Name, "esm-dev/esm.sh")
	}
}

func TestResolveDependencyVersionGitPath(t *testing.T) {
	for _, prefix := range []string{"", "github:"} {
		for _, repo := range []string{"owner/repo/extra", "owner/../repo", "owner/.", "owner/repo?query", "owner/repo#fragment", "owner/repo%2Fextra", `owner/repo\extra`} {
			version := prefix + repo + "#v1.0.0"
			if _, err := ResolveDependencyVersion(version); err == nil {
				t.Errorf("ResolveDependencyVersion(%q) returned no error", version)
			}
		}
	}
	for _, scheme := range []string{"git+https", "git+ssh", "git"} {
		for _, path := range []string{"", "/", "/owner", "/owner/", "/owner/.git", "//repo", "/owner/repo/extra", "/owner/..", "/owner/repo%3Fquery"} {
			version := scheme + "://github.com" + path
			t.Run(version, func(t *testing.T) {
				if _, err := ResolveDependencyVersion(version); err == nil {
					t.Fatal("expected an invalid repository path error")
				}
			})
		}
		for _, suffix := range []string{"", ".git"} {
			version := scheme + "://github.com/esm-dev/esm.sh" + suffix + "#v1.0.0"
			pkg, err := ResolveDependencyVersion(version)
			if err != nil || !pkg.Github || pkg.Name != "esm-dev/esm.sh" || pkg.Version != "v1.0.0" {
				t.Fatalf("ResolveDependencyVersion(%q) = %+v, %v", version, pkg, err)
			}
		}
	}
	for _, version := range []string{"github:", "github:repo", "https://pkg.pr.new", "https://pkg.pr.new/"} {
		if _, err := ResolveDependencyVersion(version); err == nil {
			t.Fatalf("ResolveDependencyVersion(%q) returned no error", version)
		}
	}
}

func TestToNpmPackageDropsInvalidDependencyNames(t *testing.T) {
	pkg := (&PackageJSONRaw{
		Dependencies:     map[string]any{"react": "19.0.0", "../escape": "1.0.0"},
		PeerDependencies: map[string]any{"vue": "3.0.0", "@scope/..": "1.0.0"},
	}).ToNpmPackage()
	if !reflect.DeepEqual(pkg.Dependencies, map[string]string{"react": "19.0.0"}) {
		t.Fatalf("dependencies = %#v", pkg.Dependencies)
	}
	if !reflect.DeepEqual(pkg.PeerDependencies, map[string]string{"vue": "3.0.0"}) {
		t.Fatalf("peer dependencies = %#v", pkg.PeerDependencies)
	}
}

func TestIsExactVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
	}{
		// exact versions
		{"Simple exact version", "1.0.0"},
		{"exact version with patch", "1.2.3"},
		{"exact version with build metadata", "1.0.0-1"},
		{"exact version with build metadata", "1.0.0+build.1"},

		// Experimental versions
		{"Experimental version", "0.0.0-experimental-c5b937576-20231219"},
		{"Experimental with caps", "1.0.0-EXPERIMENTAL"},
		{"Experimental in middle", "1.0.0-experimental.1"},

		// Beta versions
		{"Beta version", "1.0.0-beta"},
		{"Beta with number", "1.0.0-beta.1"},
		{"Beta with caps", "1.0.0-BETA"},

		// Alpha versions
		{"Alpha version", "1.0.0-alpha"},
		{"Alpha with number", "1.0.0-alpha.1"},

		// RC versions
		{"Release candidate", "1.0.0-rc"},
		{"Release candidate with number", "1.0.0-rc.1"},

		// Other prerelease versions
		{"Preview version", "1.0.0-preview"},
		{"Canary version", "1.0.0-canary"},
		{"Dev version", "1.0.0-dev"},
		{"Nightly version", "1.0.0-nightly"},
		{"Next version", "1.0.0-next"},
		{"Edge version", "1.0.0-edge"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !IsExactVersion(tt.version) {
				t.Errorf("IsExactVersion(%q) = false, want true", tt.version)
			}
		})
	}
}

func TestResolveVersionByTime(t *testing.T) {
	// Create test metadata with known versions and times, including experimental versions
	metadata := &PackageMetadata{
		Time: map[string]string{
			"created":                               "2020-01-01T00:00:00Z",
			"modified":                              "2025-01-01T00:00:00Z",
			"1.0.0":                                 "2020-06-01T00:00:00Z",
			"0.0.0-experimental-c5b937576-20231219": "2020-12-19T00:00:00Z", // Experimental version between 1.0.0 and 1.1.0
			"1.1.0":                                 "2021-01-01T00:00:00Z",
			"1.2.0-beta.1":                          "2021-06-01T00:00:00Z", // Beta version between 1.1.0 and 2.0.0
			"2.0.0":                                 "2022-01-01T00:00:00Z",
			"2.1.0":                                 "2023-01-01T00:00:00Z",
			"3.0.0":                                 "2024-01-01T00:00:00Z",
		},
		Versions: map[string]PackageJSONRaw{
			"1.0.0":                                 {Version: "1.0.0"},
			"0.0.0-experimental-c5b937576-20231219": {Version: "0.0.0-experimental-c5b937576-20231219"},
			"1.1.0":                                 {Version: "1.1.0"},
			"1.2.0-beta.1":                          {Version: "1.2.0-beta.1"},
			"2.0.0":                                 {Version: "2.0.0"},
			"2.1.0":                                 {Version: "2.1.0"},
			"3.0.0":                                 {Version: "3.0.0"},
		},
	}

	tests := []struct {
		name        string
		targetTime  time.Time
		wantVersion string
		wantErr     bool
	}{
		{
			name:        "Before any versions",
			targetTime:  time.Unix(1577836800, 0), // 2020-01-01 00:00:00 UTC
			wantVersion: "",
			wantErr:     true,
		},
		{
			name:        "Exact match with version time",
			targetTime:  time.Unix(1590969600, 0), // 2020-06-01 00:00:00 UTC (exact time of 1.0.0)
			wantVersion: "1.0.0",
		},
		{
			name:        "Skip experimental version, return exact",
			targetTime:  time.Unix(1608336000, 0), // 2020-12-19 00:00:00 UTC (exact time of experimental version)
			wantVersion: "1.0.0",                  // Should return 1.0.0, not the experimental version
		},
		{
			name:        "Between versions, skip experimental",
			targetTime:  time.Unix(1620000000, 0), // 2021-05-02 (between 1.1.0 and 2.0.0, experimental exists but should be ignored)
			wantVersion: "1.1.0",
		},
		{
			name:        "Skip beta version, return exact",
			targetTime:  time.Unix(1622505600, 0), // 2021-06-01 00:00:00 UTC (exact time of beta version)
			wantVersion: "1.1.0",                  // Should return 1.1.0, not the beta version
		},
		{
			name:        "Latest available",
			targetTime:  time.Unix(1735689600, 0), // 2025-01-01 00:00:00 UTC (after all versions)
			wantVersion: "3.0.0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveVersionByTime(metadata, tt.targetTime)
			if (err != nil) != tt.wantErr {
				t.Errorf("ResolveVersionByTime() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.wantVersion {
				t.Errorf("ResolveVersionByTime() = %v, want %v", got, tt.wantVersion)
			}
		})
	}
}

func TestResolveVersionByTimeHighestVersion(t *testing.T) {
	metadata := &PackageMetadata{
		Time:     map[string]string{"3.3.13": "2023-12-19T10:13:56.132Z", "2.7.16": "2023-12-24T15:02:21.257Z", "4.0.0-0": "2023-12-20T00:00:00Z"},
		Versions: map[string]PackageJSONRaw{"3.3.13": {}, "2.7.16": {}, "4.0.0-0": {}},
	}
	got, err := ResolveVersionByTime(metadata, time.Date(2023, 12, 25, 0, 0, 0, 0, time.UTC))
	if err != nil || got != "3.3.13" {
		t.Fatalf("ResolveVersionByTime() = %q, %v; want 3.3.13", got, err)
	}
}
