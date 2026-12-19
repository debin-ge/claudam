// The second tier's confirm box (11 §6 "界面上的确认"): never prefilled,
// nothing sent until the typed name matches exactly, the consequences on
// show, extra fields able to hold it back.
import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ConfirmBox, ConfirmOp } from "./confirm";
import type { Ops } from "./ops";

const input = (box: HTMLElement) => within(box).getByRole("textbox") as HTMLInputElement;
const send = (box: HTMLElement, label: string) => within(box).getByRole("button", { name: label }) as HTMLButtonElement;

describe("ConfirmBox", () => {
  it("sends only when the typed name matches exactly", () => {
    const onConfirm = vi.fn();
    render(<ConfirmBox label="删除这一组" name="aB3xQ9" what="组编号" consequences={<p>数据全部删掉</p>} onConfirm={onConfirm} onCancel={() => {}} />);
    const box = screen.getByRole("form", { name: "删除这一组" });
    expect(within(box).getByTestId("consequences").textContent).toBe("数据全部删掉");
    expect(input(box).value).toBe("");
    expect(send(box, "删除这一组").disabled).toBe(true);

    // Case matters; a submit by Enter with a wrong name sends nothing.
    fireEvent.change(input(box), { target: { value: "ab3xq9" } });
    expect(send(box, "删除这一组").disabled).toBe(true);
    expect(within(box).getByText("和组编号对不上，不会发")).toBeTruthy();
    fireEvent.submit(box);
    expect(onConfirm).not.toHaveBeenCalled();

    fireEvent.change(input(box), { target: { value: "aB3xQ9 " } });
    fireEvent.submit(box);
    expect(onConfirm).not.toHaveBeenCalled();

    fireEvent.change(input(box), { target: { value: "aB3xQ9" } });
    expect(send(box, "删除这一组").disabled).toBe(false);
    fireEvent.click(send(box, "删除这一组"));
    expect(onConfirm).toHaveBeenCalledWith("aB3xQ9");
  });

  it("is held back by extra fields that cannot be sent, and by a request on its way", () => {
    const onConfirm = vi.fn();
    const { rerender } = render(
      <ConfirmBox label="批删除额度" name="metal-test01" what="宿主机名" consequences={null} invalid="删除次数填 1 到 240" onConfirm={onConfirm} onCancel={() => {}} />,
    );
    const box = screen.getByRole("form", { name: "批删除额度" });
    fireEvent.change(input(box), { target: { value: "metal-test01" } });
    expect(within(box).getByText("删除次数填 1 到 240")).toBeTruthy();
    expect(send(box, "批删除额度").disabled).toBe(true);
    fireEvent.submit(box);
    rerender(<ConfirmBox label="批删除额度" name="metal-test01" what="宿主机名" consequences={null} blocked onConfirm={onConfirm} onCancel={() => {}} />);
    fireEvent.submit(screen.getByRole("form", { name: "批删除额度" }));
    expect(onConfirm).not.toHaveBeenCalled();
  });

  it("never matches an empty name", () => {
    const onConfirm = vi.fn();
    render(<ConfirmBox label="删除" name="" what="组编号" consequences={null} onConfirm={onConfirm} onCancel={() => {}} />);
    fireEvent.submit(screen.getByRole("form", { name: "删除" }));
    expect(onConfirm).not.toHaveBeenCalled();
  });
});

function fakeOps(): Ops & { run: ReturnType<typeof vi.fn> } {
  return {
    label: "",
    pending: false,
    run: vi.fn(async (_label: string, fn: () => Promise<unknown>) => {
      await fn();
    }),
    reset: () => {},
  };
}

describe("ConfirmOp", () => {
  it("opens the box, sends with the typed name, and closes; a fresh box is empty again", async () => {
    const ops = fakeOps();
    const run = vi.fn(async () => ({ kind: "done" as const }));
    render(<ConfirmOp ops={ops} gate={{ disabled: false }} label="重建网关" name="aB3xQ9" what="组编号" consequences={null} run={run} />);
    fireEvent.click(screen.getByRole("button", { name: "重建网关…" }));
    const box = screen.getByRole("form", { name: "重建网关" });
    fireEvent.change(input(box), { target: { value: "aB3xQ9" } });
    fireEvent.click(send(box, "重建网关"));
    await vi.waitFor(() => expect(run).toHaveBeenCalledWith("aB3xQ9"));
    expect(ops.run).toHaveBeenCalledWith("重建网关", expect.any(Function));
    expect(screen.queryByRole("form", { name: "重建网关" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "重建网关…" }));
    expect(input(screen.getByRole("form", { name: "重建网关" })).value).toBe("");
  });

  it("closes for good when greyed while open: it does not come back with old fields", () => {
    const ops = fakeOps();
    const run = vi.fn(async () => ({ kind: "done" as const }));
    const onOpen = vi.fn();
    const props = { ops, label: "删除这一组", name: "aB3xQ9", what: "组编号", consequences: null, run, onOpen };
    const { rerender } = render(<ConfirmOp {...props} gate={{ disabled: false }} />);
    fireEvent.click(screen.getByRole("button", { name: "删除这一组…" }));
    expect(onOpen).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("form", { name: "删除这一组" })).toBeTruthy();
    rerender(<ConfirmOp {...props} gate={{ disabled: true, reason: "控制面只读：x" }} />);
    expect(screen.queryByRole("form", { name: "删除这一组" })).toBeNull();
    rerender(<ConfirmOp {...props} gate={{ disabled: false }} />);
    expect(screen.queryByRole("form", { name: "删除这一组" })).toBeNull();
    // Opened again on purpose, the page's fields are reset.
    fireEvent.click(screen.getByRole("button", { name: "删除这一组…" }));
    expect(onOpen).toHaveBeenCalledTimes(2);
  });

  it("is greyed with the gate's reason, and cancel sends nothing", () => {
    const ops = fakeOps();
    const run = vi.fn(async () => ({ kind: "done" as const }));
    const { rerender } = render(
      <ConfirmOp ops={ops} gate={{ disabled: true, reason: "这个会话只能看" }} label="删除模板" name="gw-1" what="模板名" consequences={null} run={run} />,
    );
    const b = screen.getByRole("button", { name: "删除模板…" }) as HTMLButtonElement;
    expect(b.disabled).toBe(true);
    expect(b.title).toBe("这个会话只能看");

    rerender(<ConfirmOp ops={ops} gate={{ disabled: false }} label="删除模板" name="gw-1" what="模板名" consequences={null} run={run} />);
    fireEvent.click(screen.getByRole("button", { name: "删除模板…" }));
    fireEvent.click(within(screen.getByRole("form", { name: "删除模板" })).getByRole("button", { name: "取消" }));
    expect(screen.queryByRole("form", { name: "删除模板" })).toBeNull();
    expect(run).not.toHaveBeenCalled();
  });
});
