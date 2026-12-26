import { beforeEach, expect, test } from "vitest";
import { forgetPage, nextPage, rememberPage } from "./next";

beforeEach(() => sessionStorage.clear());

test("back to the page that wanted the login", () => {
  expect(nextPage()).toBe("/environments");
  rememberPage("/subscriptions?env=aB3xQ9");
  expect(nextPage()).toBe("/subscriptions?env=aB3xQ9");
  forgetPage();
  expect(nextPage()).toBe("/environments");
});

test("never to another address", () => {
  for (const path of ["//evil.example", "/\\evil.example", "https://evil.example", "javascript:alert(1)", ""]) {
    rememberPage(path);
    expect(nextPage()).toBe("/environments");
  }
});
