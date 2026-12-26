import { useState } from "react";
import type { Result } from "../components/dialogs";

/** One thing at a time, and what went wrong with it. */
export function useSubmit(initial: Result = null): { busy: boolean; error: Result; run: (work: () => Promise<Result>) => Promise<boolean> } {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Result>(initial);
  async function run(work: () => Promise<Result>): Promise<boolean> {
    if (busy) return false;
    setBusy(true);
    setError(null);
    const failed = await work();
    setBusy(false);
    setError(failed);
    return failed === null;
  }
  return { busy, error, run };
}
