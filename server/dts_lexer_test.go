package server

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestDtsWalker(t *testing.T) {
	const rawDts = `
/*
 * This is a multi-line comment.
 * @types: import("react")
 */
// This is a single-line comment. import("react")
// import React from "react";
/// <reference path="global.d.ts" />

import * as hooks from "./hooks";
import * as CSS from 'csstype';
import * as PropTypes from 'prop-types';
import type { Interaction as SchedulerInteraction } /* inline comment */ from "scheduler/tracing";
import DefaultExport, { AndNamed } from "scheduler/tracing";
import {
  client,
  server
} from "react-dom"
export {
  client,
  server
} from "react-dom"

export * from "react";
export = React;

import React = import('react');
import React = require("react");
import ReactDOM = { client: import('react-dom/client'), server: import('react-dom/server') }
`

	const expectedDts = `
/*
 * This is a multi-line comment.
 * @types: import("react")
 */
// This is a single-line comment. import("react")
// import React from "react";
/// <reference path="./global.d.ts" />

import * as hooks from "./hooks/index.d.ts";
import * as CSS from 'https://esm.sh/csstype@1.0.0/index.d.ts';
import * as PropTypes from 'https://esm.sh/prop-types@1.0.0/index.d.ts';
import type { Interaction as SchedulerInteraction } /* inline comment */ from "https://esm.sh/scheduler@1.0.0/tracing.d.ts";
import DefaultExport, { AndNamed } from "https://esm.sh/scheduler@1.0.0/tracing.d.ts";
import {
  client,
  server
} from "https://esm.sh/@types/react-dom@1.0.0/index.d.ts"
export {
  client,
  server
} from "https://esm.sh/@types/react-dom@1.0.0/index.d.ts"

export * from "https://esm.sh/@types/react@1.0.0/index.d.ts";
export = React;

import React = import('https://esm.sh/@types/react@1.0.0/index.d.ts');
import React = require("https://esm.sh/@types/react@1.0.0/index.d.ts");
import ReactDOM = { client: import('https://esm.sh/react-dom@1.0.0/client.d.ts'), server: import('https://esm.sh/react-dom@1.0.0/server.d.ts') }
`

	buf := bytes.NewBuffer(nil)
	err := parseDts(bytes.NewReader([]byte(rawDts)), buf, func(name string, kind TsImportKind) (string, error) {
		if kind == TsImportDecl || kind == TsImportCall {
			if name == "react" || name == "react-dom" {
				return fmt.Sprintf("https://esm.sh/@types/%s@1.0.0/index.d.ts", name), nil
			}
			if isRelPathSpecifier(name) {
				return name + "/index.d.ts", nil
			}
			pkgName, _, subPath := splitEsmPath(name)
			if len(subPath) > 0 {
				return fmt.Sprintf("https://esm.sh/%s@1.0.0/%s.d.ts", pkgName, subPath), nil
			}
			return fmt.Sprintf("https://esm.sh/%s@1.0.0/index.d.ts", pkgName), nil
		}
		return name, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if buf.String() != expectedDts {
		t.Fatal("transformed dts not match, want:", expectedDts, "got:", buf.String())
	}
}

func TestDtsWalkerEdgeCases(t *testing.T) {
	const rawDts = `type Label = 'import("react")';
type Comment = unknown; // import("react");
export { Foo };
type Text = " from 'pkg' ";
type Attr = import("pkg", { with: { "resolution-mode": "import" } }).Foo;
import { "a" as b } from "pkg";
type Slash = "\\"; export * from "slash";
`
	const expectedDts = `type Label = 'import("react")';
type Comment = unknown; // import("react");
export { Foo };
type Text = " from 'pkg' ";
type Attr = import("/resolved/pkg", { with: { "resolution-mode": "import" } }).Foo;
import { "a" as b } from "/resolved/pkg";
type Slash = "\\"; export * from "/resolved/slash";
`

	buf := bytes.NewBuffer(nil)
	err := parseDts(bytes.NewBufferString(rawDts), buf, func(specifier string, kind TsImportKind) (string, error) {
		return "/resolved/" + specifier, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if buf.String() != expectedDts {
		t.Fatalf("transformed dts not match, want:\n%s\ngot:\n%s", expectedDts, buf.String())
	}
}

func TestDtsWalkerResolveError(t *testing.T) {
	want := errors.New("resolution failed")
	buf := bytes.NewBuffer(nil)
	err := parseDts(bytes.NewBufferString(`type T = import("bad").A | import("good").B;`), buf, func(specifier string, kind TsImportKind) (string, error) {
		if specifier == "bad" {
			return "", want
		}
		return "/resolved/" + specifier, nil
	})
	if !errors.Is(err, want) {
		t.Fatalf("expected %v, got %v", want, err)
	}
}

func TestDtsWalkerBOMAndLongLine(t *testing.T) {
	long := strings.Repeat("x", 2*1024*1024)
	rawDts := "\xEF\xBB\xBFimport x from \"pkg\";\ntype Long = \"" + long + "\";\nexport * from \"./a\";\n"
	expectedDts := "import x from \"/resolved/pkg\";\ntype Long = \"" + long + "\";\nexport * from \"/resolved/./a\";\n"

	buf := bytes.NewBuffer(nil)
	err := parseDts(bytes.NewBufferString(rawDts), buf, func(specifier string, kind TsImportKind) (string, error) {
		return "/resolved/" + specifier, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if buf.String() != expectedDts {
		t.Fatalf("transformed dts not match, got prefix:\n%.80s", buf.String())
	}
}

func TestDtsWalkerCommentsAndMultiLineDecls(t *testing.T) {
	const rawDts = `/*/ import x from "in-comment";
*/
type A = 1; /*/ ; import("in-comment") */ type B = 2;
import {
  a, // }
  b
} from "x";
export {
  c
} from
  "y";
import {
  "d" as d,
} from "z";
`
	const expectedDts = `/*/ import x from "in-comment";
*/
type A = 1; /*/ ; import("in-comment") */ type B = 2;
import {
  a, // }
  b
} from "/resolved/x";
export {
  c
} from
  "/resolved/y";
import {
  "d" as d,
} from "/resolved/z";
`
	buf := bytes.NewBuffer(nil)
	err := parseDts(bytes.NewBufferString(rawDts), buf, func(specifier string, kind TsImportKind) (string, error) {
		return "/resolved/" + specifier, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if buf.String() != expectedDts {
		t.Fatalf("transformed dts not match, want:\n%s\ngot:\n%s", expectedDts, buf.String())
	}
}

func TestParseDtsInlineComment(t *testing.T) {
	for raw, want := range map[string]string{
		`import a from "a"; /* c */ import b from "b";`:                `import a from "A"; /* c */ import b from "B";`,
		`export type X = 1; /** doc */ /* c */ export { y } from "y";`: `export type X = 1; /** doc */ /* c */ export { y } from "Y";`,
		`const x = 1; /* open`:                                         `const x = 1; /* open`,
	} {
		buf := bytes.NewBuffer(nil)
		err := parseDts(bytes.NewBufferString(raw), buf, func(specifier string, kind TsImportKind) (string, error) {
			return strings.ToUpper(specifier), nil
		})
		if got := strings.TrimSpace(buf.String()); err != nil || got != want {
			t.Errorf("parseDts(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
}
