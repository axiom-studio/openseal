/** The arithmetic behind Chart: value ranges, tick values and SVG paths. */

/** The keys of T whose values are numbers: what a Chart can plot. */
export type NumberKeys<T> = { [K in keyof T]-?: T[K] extends number ? K : never }[keyof T] & string;

/** The keys of T a Chart can use along its x axis. */
export type LabelKeys<T> = { [K in keyof T]-?: T[K] extends string | number | Date ? K : never }[keyof T] & string;

/** Round tick values covering min..max, always including zero for bars. */
export function niceTicks(min: number, max: number, count = 4): number[] {
  if (!Number.isFinite(min) || !Number.isFinite(max)) return [0, 1];
  if (min === max) {
    const pad = min === 0 ? 1 : Math.abs(min) * 0.5;
    min -= pad;
    max += pad;
  }
  const rough = (max - min) / Math.max(1, count);
  const power = 10 ** Math.floor(Math.log10(rough));
  const step = [1, 2, 2.5, 5, 10].map(factor => factor * power).find(candidate => candidate >= rough) ?? 10 * power;
  const start = Math.floor(min / step) * step;
  const end = Math.ceil(max / step) * step;
  const ticks: number[] = [];
  for (let value = start; value <= end + step / 2; value += step) ticks.push(Number(value.toPrecision(12)));
  return ticks;
}

/** Maps a value in domain to a coordinate in range. */
export function scale(domain: readonly [number, number], range: readonly [number, number]): (value: number) => number {
  const [d0, d1] = domain;
  const [r0, r1] = range;
  const span = d1 - d0 || 1;
  return value => r0 + ((value - d0) / span) * (r1 - r0);
}

/** The y range a chart's series need: bars always start from zero. */
export function valueRange(values: readonly number[], fromZero: boolean): [number, number] {
  const finite = values.filter(Number.isFinite);
  if (finite.length === 0) return [0, 1];
  let min = Math.min(...finite);
  let max = Math.max(...finite);
  if (fromZero) {
    min = Math.min(0, min);
    max = Math.max(0, max);
  }
  return [min, max];
}

/** An SVG path through points; a missing value breaks the line. */
export function linePath(points: ReadonlyArray<readonly [number, number] | null>): string {
  let path = "";
  let drawing = false;
  for (const point of points) {
    if (!point) {
      drawing = false;
      continue;
    }
    path += `${drawing ? "L" : "M"}${round(point[0])},${round(point[1])}`;
    drawing = true;
  }
  return path;
}

/** Which x labels to print so they never crowd: every nth, always the last. */
export function labelIndexes(count: number, room: number): number[] {
  if (count <= 0) return [];
  const every = Math.max(1, Math.ceil(count / Math.max(1, room)));
  const indexes: number[] = [];
  for (let index = 0; index < count; index += every) indexes.push(index);
  if (indexes[indexes.length - 1] !== count - 1) {
    if (count - 1 - indexes[indexes.length - 1] < every / 2 && indexes.length > 1) indexes.pop();
    indexes.push(count - 1);
  }
  return indexes;
}

/** A short form of a number for axes: 1.2k, 3.4M. */
export function compactNumber(value: number): string {
  const size = Math.abs(value);
  if (size >= 1e9) return trim(value / 1e9) + "B";
  if (size >= 1e6) return trim(value / 1e6) + "M";
  if (size >= 1e4) return trim(value / 1e3) + "k";
  return trim(value);
}

function trim(value: number): string {
  return String(Number(value.toFixed(Math.abs(value) < 10 ? 2 : 1)));
}

function round(value: number): number {
  return Math.round(value * 10) / 10;
}
