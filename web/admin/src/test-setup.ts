import { cleanup } from "@testing-library/react";
import { afterEach } from "vitest";

afterEach(() => {
  // dev/*.test.ts run in node: no DOM to clean.
  if (typeof document === "undefined") return;
  cleanup();
  document.cookie.split(";").forEach((part) => {
    const name = part.split("=")[0]?.trim();
    if (name) document.cookie = `${name}=; Path=/; Max-Age=0`;
  });
});
