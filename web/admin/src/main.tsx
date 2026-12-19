import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { createApp } from "./App";
import { DevBanner } from "./components/DevBanner";
import "./index.css";

// __CC_DEV__ is a constant (vite.config.ts): outside the dev server this
// is createApp(null) and DevBanner is dropped from the build.
const App = createApp(__CC_DEV__ === null ? null : { mode: __CC_DEV__, Banner: DevBanner });
const root = document.getElementById("root");
if (!root) throw new Error("no #root");
createRoot(root).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
