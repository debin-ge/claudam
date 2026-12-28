// What a tenant opened, approved or reset now gets (08 §5.24, 11 §5): all
// install items in their order, not to be chosen here; a link to where the
// order is set.
import { Link } from "react-router";
import { useSoftwareList } from "../api/queries";

export function AutoSoftware() {
  const q = useSoftwareList();
  const items = q.data ? (q.data.items ?? []) : undefined;
  return (
    <p className="text-sm text-muted-foreground" data-testid="auto-software">
      {items === undefined ? (
        q.isError ? (
          "没取到安装项的列表：照样会自动装全部安装项。"
        ) : (
          "正在取安装项的列表…"
        )
      ) : items.length === 0 ? (
        "没有安装项：什么都不装。"
      ) : (
        <>
          会自动按次序装：<span className="font-mono text-foreground">{items.map((i) => i.name).join("、")}</span>。
        </>
      )}{" "}
      <Link to="/software" className="underline underline-offset-2 hover:text-foreground">
        到安装项页改
      </Link>
    </p>
  );
}
