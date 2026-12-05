// Unit abbreviation toggle (localStorage: compactUnits, default ON).
// When enabled: zh locale ≥1e8 → X.X亿, ≥1e4 → X.X万; en locale ≥1e9 → B, ≥1e6 → M, ≥1e3 → K.
// When disabled: always full thousand-separated numbers.
// Toggle entry: Settings > Security > "Unit abbreviation".
const COMPACT_KEY = 'compactUnits';

export function isCompactUnitsEnabled(): boolean {
  if (typeof localStorage === 'undefined') return true;
  const v = localStorage.getItem(COMPACT_KEY);
  return v === null ? true : v !== '0';
}

export function setCompactUnits(on: boolean): void {
  if (typeof localStorage === 'undefined') return;
  localStorage.setItem(COMPACT_KEY, on ? '1' : '0');
}

// Provider card toggle persistence (localStorage: providerTogglePersistent).
// When ON the on/off switch on each provider card is always visible on every
// width; when OFF it stays hidden behind a hover reveal at the sm breakpoint.
const TOGGLE_PERSISTENT_KEY = 'providerTogglePersistent';

export function isProviderTogglePersistent(): boolean {
  if (typeof localStorage === 'undefined') return true;
  const v = localStorage.getItem(TOGGLE_PERSISTENT_KEY);
  return v === null ? true : v !== '0';
}

export function setProviderTogglePersistent(on: boolean): void {
  if (typeof localStorage === 'undefined') return;
  localStorage.setItem(TOGGLE_PERSISTENT_KEY, on ? '1' : '0');
}

export function fmtTokens(n?: number, locale = 'en', force = false): string {
  const v = n || 0;
  if (!force && !isCompactUnitsEnabled()) return v.toLocaleString();
  const zh = String(locale).startsWith('zh');
  if (zh) {
    if (v >= 1e8) return `${(v / 1e8).toFixed(1)}亿`;
    if (v >= 1e4) return `${(v / 1e4).toFixed(1)}万`;
    return v.toLocaleString();
  }
  // The largest unit that fits, with a rounded-up label carried into the next
  // unit. Without the carry a count just under a boundary printed seven
  // characters ("999.95M" -> "1000.0M", "1e12" -> "1000.0B"), which overflows a
  // chart axis and clips the leading digit (decolua/9router 6e3c16a1, #5670).
  for (let i = 0; i < TOKEN_UNITS.length; i++) {
    const [scale, suffix] = TOKEN_UNITS[i];
    if (v < scale) continue;
    const scaled = v / scale;
    if (scaled >= 999.95 && i > 0) {
      const [nextScale, nextSuffix] = TOKEN_UNITS[i - 1];
      return `${(v / nextScale).toFixed(1)}${nextSuffix}`;
    }
    return `${scaled.toFixed(1)}${suffix}`;
  }
  return v.toLocaleString();
}

// Token units, largest first: T exists so a trillion stops reading as "1000.0B".
const TOKEN_UNITS: [number, string][] = [
  [1e12, 'T'],
  [1e9, 'B'],
  [1e6, 'M'],
  [1e3, 'K'],
];