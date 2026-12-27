import { OnxValidationError } from './errors.ts';

export const ONXC_DECIMALS = 9;
export const NANO_PER_ONXC = 1_000_000_000n;
export const MAX_SUPPLY_ONXC = 100_000_000n;
export const MAX_SUPPLY_NANO = MAX_SUPPLY_ONXC * NANO_PER_ONXC;
export const MAX_UINT64 = (1n << 64n) - 1n;

const DECIMAL_ONXC_RE = /^\d+(?:\.\d{1,9})?$/;

/**
 * Parses a decimal ONXC string (up to 9 fractional digits) into exact atomic
 * nano-ONXC BigInt base units without floating-point rounding drift.
 */
export function parseOnxcToNano(decimalStr: string): bigint {
  const trimmed = decimalStr.trim();
  if (!DECIMAL_ONXC_RE.test(trimmed)) {
    throw new OnxValidationError(
      `Invalid ONXC amount "${decimalStr}": expected non-negative decimal with at most ${ONXC_DECIMALS} decimal places`,
    );
  }
  const [wholeStr, fracStr = ''] = trimmed.split('.');
  const whole = BigInt(wholeStr ?? '0') * NANO_PER_ONXC;
  const frac = BigInt(fracStr.padEnd(ONXC_DECIMALS, '0'));
  const total = whole + frac;
  if (total > MAX_UINT64) {
    throw new OnxValidationError(`Amount "${decimalStr}" overflows uint64 nano-ONXC`);
  }
  return total;
}

/**
 * Formats atomic nano-ONXC base units into an exact canonical decimal ONXC string.
 */
export function formatNanoToOnxc(nano: bigint): string {
  if (nano < 0n) {
    throw new OnxValidationError('nano-ONXC amount cannot be negative');
  }
  const whole = nano / NANO_PER_ONXC;
  const rem = nano % NANO_PER_ONXC;
  if (rem === 0n) {
    return whole.toString();
  }
  const frac = rem.toString().padStart(ONXC_DECIMALS, '0').replace(/0+$/, '');
  return `${whole.toString()}.${frac}`;
}
