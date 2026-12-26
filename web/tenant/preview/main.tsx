// The preview (M14-02): the real pages with made-up data and no API, in one
// file, with a bar at the bottom to go through the scenes.
import { useEffect, useMemo, useState } from "react";
import { createRoot } from "react-dom/client";
import { CSPProvider } from "@base-ui/react/csp-provider";
import { ChevronLeftIcon, ChevronRightIcon, MonitorIcon, SmartphoneIcon } from "lucide-react";
import { RouterProvider, createHashRouter, useLocation, useNavigate } from "react-router";
import { Button } from "../src/components/ui/button";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "../src/components/ui/select";
import { scenes, type Scene } from "./scenes";
import "../src/index.css";

const pages = [...new Set(scenes.map((s) => s.page))];
const urlOf = (s: Scene, phone: boolean) => `${s.path}?s=${s.key}${phone ? "&in=phone" : ""}`;

function Choose({ label, value, items, onChange }: { label: string; value: string; items: { value: string; label: string }[]; onChange: (v: string) => void }) {
  return (
    <Select value={value} onValueChange={(v) => typeof v === "string" && onChange(v)} items={items}>
      <SelectTrigger size="sm" aria-label={label} className="min-w-0 bg-background">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {items.map((i) => (
          <SelectItem key={i.value} value={i.value}>
            {i.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

function Bar({ scene, phone, setPhone }: { scene: Scene; phone: boolean; setPhone: (on: boolean) => void }) {
  const navigate = useNavigate();
  const go = (s: Scene | undefined) => s && navigate(urlOf(s, false));
  const at = scenes.indexOf(scene);
  return (
    <div data-scenes={scenes.map((s) => urlOf(s, false)).join(" ")} className="fixed inset-x-0 bottom-0 z-40 flex h-12 items-center gap-2 border-t bg-sidebar-accent px-3 text-sm md:px-4">
      <span className="shrink-0 text-xs text-muted-foreground max-lg:hidden">样子预览，数据是编的</span>
      <Choose label="页面" value={scene.page} items={pages.map((p) => ({ value: p, label: p }))} onChange={(p) => go(scenes.find((s) => s.page === p))} />
      <Choose label="情形" value={scene.key} items={scenes.filter((s) => s.page === scene.page).map((s) => ({ value: s.key, label: s.name }))} onChange={(k) => go(scenes.find((s) => s.key === k))} />
      <div className="ml-auto flex shrink-0 items-center gap-1">
        <Button size="sm" variant="outline" className="max-md:hidden" onClick={() => setPhone(!phone)}>
          {phone ? <MonitorIcon /> : <SmartphoneIcon />}
          {phone ? "电脑宽度" : "手机宽度"}
        </Button>
        <Button size="icon-sm" variant="outline" aria-label="上一个" disabled={at === 0} onClick={() => go(scenes[at - 1])}>
          <ChevronLeftIcon />
        </Button>
        <span className="w-12 text-center text-xs text-muted-foreground tabular-nums">
          {at + 1} / {scenes.length}
        </span>
        <Button size="icon-sm" variant="outline" aria-label="下一个" disabled={at === scenes.length - 1} onClick={() => go(scenes[at + 1])}>
          <ChevronRightIcon />
        </Button>
      </div>
    </div>
  );
}

// In the phone-sized frame: settled when it loads, links inside keep it.
const framed = window.location.hash.includes("in=phone");

function Shell() {
  const { pathname, search, key: visit } = useLocation();
  const [phone, setPhone] = useState(false);
  const wanted = new URLSearchParams(search).get("s");
  // A link inside a page has no scene: the usual one of its path.
  const usual = pathname.startsWith("/environments") && pathname !== "/environments/apply" ? scenes.find((s) => s.key === "env") : scenes.find((s) => s.path === pathname);
  const scene = scenes.find((s) => s.key === wanted) ?? usual ?? scenes[0]!;

  useEffect(() => {
    if (phone) return;
    window.scrollTo(0, 0);
    let on = true;
    delete document.documentElement.dataset.settled;
    const timer = setTimeout(() => {
      const played = scene.play?.() ?? Promise.resolve();
      played.then(
        () => {
          // For the checks (e2e/): the scene is as it should look.
          if (on) document.documentElement.dataset.settled = scene.key;
        },
        (err: unknown) => {
          if (on) console.error(err);
        },
      );
    }, 60);
    return () => {
      on = false;
      clearTimeout(timer);
    };
  }, [scene, visit, phone]);

  const src = useMemo(() => `${window.location.href.split("#")[0]}#${urlOf(scene, true)}`, [scene]);
  // Each visit starts the page afresh; one by address keeps its visit key.
  const fresh = `${scene.key} ${visit}`;
  if (framed) return <div key={fresh}>{scene.element}</div>;
  return (
    <>
      {phone ? (
        <div className="grid min-h-screen place-items-center bg-muted px-4 pt-6 pb-18">
          <iframe key={src} title={`手机宽度：${scene.page}，${scene.name}`} src={src} className="h-[min(calc(100vh-6rem),844px)] w-[390px] rounded-xl border bg-background shadow-lg" />
        </div>
      ) : (
        <div key={fresh} className="pb-12">
          {scene.element}
        </div>
      )}
      <Bar scene={scene} phone={phone} setPhone={setPhone} />
    </>
  );
}

const root = document.getElementById("root");
if (!root) throw new Error("no #root");
createRoot(root).render(
  <CSPProvider disableStyleElements>
    <RouterProvider router={createHashRouter([{ path: "*", element: <Shell /> }])} />
  </CSPProvider>,
);
