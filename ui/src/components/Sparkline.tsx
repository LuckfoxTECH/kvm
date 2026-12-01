import { cx } from "@/cva.config";

/**
 * Sparkline renders a tiny inline line chart from a numeric series.
 * It is meant for collapsed stats rows where a full StatChart is too tall.
 */
export default function Sparkline({
  values,
  width = 72,
  height = 22,
  className,
}: {
  values: number[];
  width?: number;
  height?: number;
  className?: string;
}) {
  const points = values.filter(value => Number.isFinite(value));
  if (points.length < 2) {
    return (
      <svg
        width={width}
        height={height}
        viewBox={`0 0 ${width} ${height}`}
        className={cx("shrink-0 text-slate-400 dark:text-slate-500", className)}
        aria-hidden="true"
      >
        <line
          x1={0}
          y1={height - 1}
          x2={width}
          y2={height - 1}
          stroke="currentColor"
          strokeWidth={1}
          strokeDasharray="2 3"
        />
      </svg>
    );
  }

  let min = points[0];
  let max = points[0];
  for (const value of points) {
    if (value < min) min = value;
    if (value > max) max = value;
  }
  const span = max - min;
  const pad = 2;
  const usableHeight = height - pad * 2;
  const step = points.length > 1 ? width / (points.length - 1) : width;

  const coords = points.map((value, index) => {
    const x = index * step;
    // Flat series would divide by zero; draw them on the middle line.
    const ratio = span === 0 ? 0.5 : (value - min) / span;
    const y = pad + (1 - ratio) * usableHeight;
    return `${x.toFixed(2)},${y.toFixed(2)}`;
  });

  return (
    <svg
      width={width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      preserveAspectRatio="none"
      className={cx("shrink-0 text-blue-500 dark:text-blue-400", className)}
      aria-hidden="true"
    >
      <polyline
        points={coords.join(" ")}
        fill="none"
        stroke="currentColor"
        strokeWidth={1.25}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}
