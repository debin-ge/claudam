// A QR code drawn by React (11 §3.8, §7): uqr computes the modules, this
// draws them as one SVG path. No innerHTML, no data: URL, nothing fetched.
import { useMemo } from "react";
import { encode } from "uqr";

/** The dark modules as an SVG path: one 1×1 square per module, row by row. */
export function qrPath(text: string): { size: number; d: string } {
  // A 4-module quiet zone (ISO/IEC 18004), medium error correction.
  const { data, size } = encode(text, { ecc: "M", border: 4 });
  let d = "";
  data.forEach((row, y) => {
    row.forEach((dark, x) => {
      if (dark) d += `M${x} ${y}h1v1h-1z`;
    });
  });
  return { size, d };
}

export function QRCode({ text, label, px = 224 }: { text: string; label: string; px?: number }) {
  const { size, d } = useMemo(() => qrPath(text), [text]);
  return (
    <svg
      role="img"
      aria-label={label}
      width={px}
      height={px}
      viewBox={`0 0 ${size} ${size}`}
      shapeRendering="crispEdges"
      className="rounded-md border bg-white"
      data-testid="qr-code"
    >
      <rect width={size} height={size} fill="#fff" />
      <path d={d} fill="#000" />
    </svg>
  );
}
