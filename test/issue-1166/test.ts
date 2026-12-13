import { assertEquals } from "jsr:@std/assert";
import { parse } from "http://localhost:8080/dotenv@17.2.0";

Deno.test("issue #1166 parses dotenv values", () => {
  assertEquals(parse("BASIC=basic").BASIC, "basic");
});
