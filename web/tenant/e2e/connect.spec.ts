import { environment, expect, test } from "./backend";

for (const keySource of ["generated", "own"] as const) {
  test(`one copy includes host verification and login on each OS (key source: ${keySource})`, async ({ page, api, context }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    api.login();
    api.environments = [{ ...environment, access: { ...environment.access, keySource, privateKeyStored: keySource === "generated" } }];
    await page.goto("/environments");
    const card = page.getByRole("region", { name: "连接", exact: true });
    for (const os of ["macOS", "Linux", "Windows"]) {
      await card.getByRole("tab", { name: os, exact: true }).click();
      const panel = card.getByRole("tabpanel", { name: os });
      await expect(panel.getByRole("button", { name: /^复制：/ })).toHaveCount(1);
      const line = await panel.locator("code").filter({ hasText: "HostKeyAlias=" }).innerText();
      expect(line).not.toMatch(/[\r\n]/);
      expect(line).toContain(os === "Windows" ? "Add-Content" : ">> ~/.ssh/known_hosts");
      expect(line).toContain("claudam-ab3xq9 ssh-ed25519 ");
      expect(line).toContain("-o StrictHostKeyChecking=yes -o HostKeyAlias=claudam-ab3xq9 -p 20007 aB3xQ9@192.0.2.10");
      expect(line.includes("ssh -i ")).toBe(keySource === "generated");
      await panel.getByRole("button", { name: "复制：连接命令" }).click();
      await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(line);
    }
    expect(api.changes).toEqual([]);
  });
}
