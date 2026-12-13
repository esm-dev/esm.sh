import { assert } from "jsr:@std/assert";

import * as React from "http://localhost:8080/react@18&dev";
import { renderToString } from "http://localhost:8080/react-dom@18&dev/server";

Deno.test("react@18?dev", () => {
  assert("default" in React);
  const html = renderToString(
    <main>
      <h1>Hi :)</h1>
    </main>,
  );
  assert(
    typeof html === "string" &&
      html.includes("<h1>Hi :)</h1>") &&
      html.includes("<main") && html.includes("</main>"),
  );
});
