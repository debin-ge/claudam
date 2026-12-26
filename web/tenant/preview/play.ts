// Brings a page to the state a scene shows by using it, as a person would:
// the pages themselves know nothing of the preview.

const wait = (ms: number) => new Promise((done) => setTimeout(done, ms));

async function find<T>(what: string, look: () => T | undefined): Promise<T> {
  for (let i = 0; i < 60; i++) {
    const found = look();
    if (found !== undefined) return found;
    await wait(25);
  }
  throw new Error(`preview: no ${what}`);
}

export async function shown(text: string): Promise<void> {
  await find(`dialog ${text}`, () => (scope().textContent?.includes(text) && scope() !== document ? true : undefined));
}

/** The dialog on top, else the page. */
function scope(): ParentNode {
  const open = [...document.querySelectorAll('[role="alertdialog"], [role="dialog"]')];
  return open.at(-1) ?? document;
}

export async function click(name: string): Promise<void> {
  const button = await find(`button ${name}`, () =>
    [...scope().querySelectorAll<HTMLButtonElement>("main button, form button")].find((b) => b.textContent?.trim() === name && !b.disabled),
  );
  button.click();
  await wait(50);
}

export async function type(label: string, text: string): Promise<void> {
  const input = await find(`field ${label}`, () => {
    const l = [...scope().querySelectorAll("label")].find((x) => x.textContent?.trim().startsWith(label));
    const control = l && document.getElementById(l.htmlFor);
    return control instanceof HTMLInputElement || control instanceof HTMLTextAreaElement ? control : undefined;
  });
  const proto = input instanceof HTMLInputElement ? HTMLInputElement.prototype : HTMLTextAreaElement.prototype;
  Object.getOwnPropertyDescriptor(proto, "value")?.set?.call(input, text);
  input.dispatchEvent(new Event("input", { bubbles: true }));
  await wait(50);
}
