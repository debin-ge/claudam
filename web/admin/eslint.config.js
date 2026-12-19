import { defineConfig } from "eslint/config";
import js from "@eslint/js";
import tseslint from "typescript-eslint";
import reactHooks from "eslint-plugin-react-hooks";

// Untrusted text is always shown as text (11 §4.1): no HTML injection.
const noHTML = [
  {
    selector: "JSXAttribute[name.name='dangerouslySetInnerHTML']",
    message: "Show untrusted text as text (11 §4.1).",
  },
  {
    selector: "AssignmentExpression > MemberExpression[property.name=/^(innerHTML|outerHTML)$/]",
    message: "Show untrusted text as text (11 §4.1).",
  },
  {
    selector: "CallExpression[callee.property.name=/^(insertAdjacentHTML|write|writeln)$/]",
    message: "Show untrusted text as text (11 §4.1).",
  },
];

export default defineConfig(
  { ignores: ["dist/", "node_modules/", "src/api/schema.d.ts"] },
  js.configs.recommended,
  tseslint.configs.recommended,
  reactHooks.configs.flat["recommended-latest"],
  {
    rules: {
      "no-restricted-syntax": ["error", ...noHTML],
      // Pages never register a Service Worker (11 §4.3).
      "no-restricted-properties": [
        "error",
        { object: "navigator", property: "serviceWorker", message: "No Service Worker (11 §4.3)." },
      ],
    },
  },
);
