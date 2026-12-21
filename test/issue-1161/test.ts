import { assertEquals } from "jsr:@std/assert";
import { Client } from "http://localhost:8080/@modelcontextprotocol/sdk@1.15.0/client/index.js";

Deno.test("issue #1161 exposes Client.connect", () => {
  const client = new Client({ name: "test", version: "1.0.0" });
  assertEquals(typeof client.connect, "function");
});
