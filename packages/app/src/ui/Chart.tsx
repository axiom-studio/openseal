/** Chart: a simple line or bar chart drawn in SVG. */
import { type ReactNode, useEffect, useState } from "react";
import type { Anchored } from "./anchor.ts";
import { useAnchor } from "./basics.tsx";
import { type LabelKeys, type NumberKeys, compactNumber, labelIndexes, linePath, niceTicks, scale, valueRange } from "./chart-scale.ts";

export interface ChartSeries<T> {
  /** The numeric field to plot. */
  key: NumberKeys<T>;
  label: string;
  /** A CSS colour; by default the kit's chart colours in order. */
  color?: string;
}

export interface ChartProps<T> extends Anchored {
  type: "line" | "bar";
  data: readonly T[];
  /** The field along the x axis, one point or bar group per row, in the order given. */
  x: LabelKeys<T>;
  series: readonly ChartSeries<T>[];
  /** Height in pixels. Width fills the container. */
  height?: number;
  /** Formats values on the axis and in tooltips. */
  formatValue?: (value: number) => string;
  /** Formats x labels; Dates default to a short day and month. */
  formatX?: (value: T[LabelKeys<T>]) => string;
  /** A short caption read by screen readers and shown nowhere else. */
  label?: string;
  /** Shown instead of the chart when there is no data. */
  empty?: ReactNode;
}

const PALETTE = ["var(--seal-chart-1)", "var(--seal-chart-2)", "var(--seal-chart-3)", "var(--seal-chart-4)", "var(--seal-chart-5)"];
const PAD = { top: 12, right: 12, bottom: 28, left: 44 };

/** A line or bar chart of one or more series over the rows of data. */
export function Chart<T>({ type, data, x, series, height = 220, formatValue = compactNumber, formatX, label, empty, anchor }: ChartProps<T>) {
  const name = useAnchor("chart", anchor, label ?? series.map(line => line.key).join(" "));
  const [box, width] = useWidth();
  if (data.length === 0) return <figure className="sui-chart" data-anchor={name}><div ref={box} className="sui-chart-box">{empty ?? <div className="sui-chart-empty">No data yet</div>}</div></figure>;

  const values = data.flatMap(row => series.map(line => row[line.key] as number));
  const [low, high] = valueRange(values, type === "bar");
  const ticks = niceTicks(low, high);
  const plotWidth = Math.max(1, width - PAD.left - PAD.right);
  const plotHeight = Math.max(1, height - PAD.top - PAD.bottom);
  const y = scale([ticks[0], ticks[ticks.length - 1]], [PAD.top + plotHeight, PAD.top]);
  const slot = plotWidth / data.length;
  const center = (index: number) => PAD.left + slot * index + slot / 2;
  const xText = (row: T) => {
    const value = row[x] as T[LabelKeys<T>];
    if (formatX) return formatX(value);
    return value instanceof Date ? value.toLocaleDateString(undefined, { day: "numeric", month: "short" }) : String(value);
  };
  const colorOf = (index: number) => series[index].color ?? PALETTE[index % PALETTE.length];
  const shown = labelIndexes(data.length, Math.floor(plotWidth / 72));

  return (
    <figure className="sui-chart" data-anchor={name}>
      <div ref={box} className="sui-chart-box">
        <svg width={width} height={height} role="img" aria-label={label ?? series.map(line => line.label).join(", ")}>
          {ticks.map(tick => (
            <g key={tick}>
              <line className="sui-chart-grid" x1={PAD.left} x2={PAD.left + plotWidth} y1={y(tick)} y2={y(tick)} />
              <text className="sui-chart-axis" x={PAD.left - 8} y={y(tick)} textAnchor="end" dominantBaseline="middle">{formatValue(tick)}</text>
            </g>
          ))}
          {shown.map(index => (
            <text key={index} className="sui-chart-axis" x={center(index)} y={height - 8} textAnchor="middle">{xText(data[index])}</text>
          ))}
          {type === "bar"
            ? <Bars data={data} series={series} y={y} slot={slot} left={PAD.left} colorOf={colorOf} xText={xText} formatValue={formatValue} />
            : series.map((line, index) => {
              const points = data.map((row, at) => {
                const value = row[line.key] as number;
                return Number.isFinite(value) ? [center(at), y(value)] as const : null;
              });
              return (
                <g key={line.key} style={{ color: colorOf(index) }}>
                  <path className="sui-chart-line" d={linePath(points)} />
                  {points.map((point, at) => point && (
                    <circle key={at} className="sui-chart-dot" cx={point[0]} cy={point[1]} r={data.length > 40 ? 0 : 3.5}>
                      <title>{`${xText(data[at])} · ${line.label}: ${formatValue(data[at][line.key] as number)}`}</title>
                    </circle>
                  ))}
                </g>
              );
            })}
        </svg>
      </div>
      {series.length > 1 && (
        <figcaption className="sui-chart-legend">
          {series.map((line, index) => <span key={line.key}><i style={{ background: colorOf(index) }} />{line.label}</span>)}
        </figcaption>
      )}
    </figure>
  );
}

interface BarsProps<T> {
  data: readonly T[];
  series: readonly ChartSeries<T>[];
  y: (value: number) => number;
  slot: number;
  left: number;
  colorOf: (index: number) => string;
  xText: (row: T) => string;
  formatValue: (value: number) => string;
}

function Bars<T>({ data, series, y, slot, left, colorOf, xText, formatValue }: BarsProps<T>) {
  const groupWidth = Math.min(slot * 0.7, 28 * series.length);
  const barWidth = groupWidth / series.length;
  const zero = y(0);
  return <>
    {data.map((row, at) => series.map((line, index) => {
      const value = row[line.key] as number;
      if (!Number.isFinite(value)) return null;
      const top = Math.min(y(value), zero);
      return (
        <rect key={`${at}-${line.key}`} className="sui-chart-bar" x={left + slot * at + (slot - groupWidth) / 2 + barWidth * index} y={top}
          width={Math.max(1, barWidth - 2)} height={Math.max(1, Math.abs(y(value) - zero))} rx={Math.min(6, barWidth / 3)} fill={colorOf(index)}>
          <title>{`${xText(row)} · ${line.label}: ${formatValue(value)}`}</title>
        </rect>
      );
    }))}
  </>;
}

/** A ref for an element and its width, following resizes; 600 until measured. */
function useWidth(): [(node: HTMLDivElement | null) => void, number] {
  const [node, setNode] = useState<HTMLDivElement | null>(null);
  const [width, setWidth] = useState(600);
  useEffect(() => {
    if (!node) return;
    setWidth(node.clientWidth || 600);
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(entries => setWidth(Math.round(entries[0].contentRect.width) || 600));
    observer.observe(node);
    return () => observer.disconnect();
  }, [node]);
  return [setNode, width];
}
