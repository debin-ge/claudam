// Helpers for the unit tests (not built into the page).
import { act, fireEvent, screen, within } from "@testing-library/react";

/**
 * Picks an option of a shadcn/ui Select (Base UI) in jsdom: open the
 * combobox, then press the option. Base UI takes a mouse click on an option
 * only after a pointerdown on it (a click from a drag that started on the
 * trigger does not select), so both are sent.
 */
export async function pickOption(combobox: HTMLElement, option: string | RegExp) {
  await act(async () => {
    fireEvent.click(combobox);
  });
  const listbox = await screen.findByRole("listbox");
  const opt = within(listbox).getByRole("option", { name: option });
  await act(async () => {
    fireEvent.pointerDown(opt, { pointerType: "mouse", button: 0 });
    fireEvent.click(opt);
  });
}
