import { OnxValidationError } from './errors.ts';

export const ADDRESS_SIZE = 32;
export const HASH_SIZE = 32;

const HEX_64_RE = /^[0-9a-fA-F]{64}$/;
const HEX_EVEN_RE = /^[0-9a-fA-F]*$/;

export function stripHexPrefix(raw: string): string {
  const s = raw.trim();
  if (s.startsWith('0x') || s.startsWith('0X')) {
    return s.slice(2);
  }
  return s;
}

export function isValidAddress(raw: string): boolean {
  return HEX_64_RE.test(stripHexPrefix(raw));
}

export function normalizeAddress(raw: string): string {
  const clean = stripHexPrefix(raw);
  if (!HEX_64_RE.test(clean)) {
    throw new OnxValidationError(`Invalid 32-byte ONX Chain address: "${raw}"`);
  }
  return `0x${clean.toLowerCase()}`;
}

export function normalizeHash(raw: string): string {
  const clean = stripHexPrefix(raw);
  if (!HEX_64_RE.test(clean)) {
    throw new OnxValidationError(`Invalid 32-byte SHA-3-256 hash: "${raw}"`);
  }
  return `0x${clean.toLowerCase()}`;
}

export function hexToBytes(raw: string, expectedBytes?: number): Uint8Array {
  const clean = stripHexPrefix(raw);
  if (clean.length % 2 !== 0 || !HEX_EVEN_RE.test(clean)) {
    throw new OnxValidationError('Hex string must have an even number of valid hex characters');
  }
  const len = clean.length / 2;
  if (expectedBytes !== undefined && len !== expectedBytes) {
    throw new OnxValidationError(`Expected ${expectedBytes} bytes, got ${len}`);
  }
  const out = new Uint8Array(len);
  for (let i = 0; i < len; i++) {
    out[i] = Number.parseInt(clean.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}

export function bytesToHex(bytes: Uint8Array, withPrefix = false): string {
  let out = withPrefix ? '0x' : '';
  for (let i = 0; i < bytes.length; i++) {
    out += (bytes[i] ?? 0).toString(16).padStart(2, '0');
  }
  return out;
}
