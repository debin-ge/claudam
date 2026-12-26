import { useEffect, useState } from "react";
import { useLocation, useNavigate } from "react-router";

/**
 * What follows the # of the address. It holds a token or a result, so it is
 * taken out of the address bar, and out of the history, at once (12 §8.3).
 */
export function useTakenHash(): string {
  const { hash, pathname, search, state } = useLocation();
  const navigate = useNavigate();
  const [taken, setTaken] = useState(hash);
  // Another link opened in the same tab.
  if (hash !== "" && hash !== taken) setTaken(hash);
  useEffect(() => {
    if (hash !== "") void navigate({ pathname, search }, { replace: true, state: state as unknown });
  }, [hash, pathname, search, state, navigate]);
  return taken.slice(1);
}
