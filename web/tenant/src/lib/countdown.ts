import { useEffect, useState } from "react";

/** The seconds left, by a clock nobody sets; calls onEnd once they are over. */
export function useCountdown(seconds: number, onEnd: () => void): number {
  const [left, setLeft] = useState(seconds);
  useEffect(() => {
    const from = performance.now();
    const timer = setInterval(() => {
      const rest = Math.ceil(seconds - (performance.now() - from) / 1000);
      if (rest <= 0) onEnd();
      else setLeft(rest);
    }, 250);
    return () => clearInterval(timer);
  }, [seconds, onEnd]);
  return left;
}
