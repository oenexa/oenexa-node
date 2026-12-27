import { ADDRESS_SIZE, HASH_SIZE, bytesToHex, hexToBytes, normalizeAddress } from './address.ts';
import { OnxValidationError } from './errors.ts';

export const TX_BINARY_MAGIC_V1 = new TextEncoder().encode('ONXTX01');
export const PROTOCOL_VERSION = 1;
export const PUBLIC_KEY_SIZE = 1952;
export const SIGNATURE_SIZE = 3309;
export const MAX_TX_DATA_SIZE = 1024 * 1024;
export const TX_FIXED_HEADER_SIZE = 1 + 1 + 8 + 8 + ADDRESS_SIZE * 2 + 8 * 4; // 114 bytes

export const TxType = {
  Transfer: 1,
  Deploy: 2,
  Call: 3,
  Stake: 4,
  Unstake: 5,
} as const;

export type TxTypeCode = (typeof TxType)[keyof typeof TxType];

export interface CanonicalTransaction {
  version: number;
  type: number;
  chainId: bigint;
  nonce: bigint;
  from: string;
  to: string;
  amount: bigint;
  gasLimit: bigint;
  gasPrice: bigint;
  timestamp: bigint;
  data: Uint8Array;
  publicKey: Uint8Array;
  signature: Uint8Array;
  hash: Uint8Array;
}

export type Sha3_256Fn = (parts: readonly Uint8Array[]) => Uint8Array;

function assertUint64(val: bigint, name: string): void {
  if (val < 0n || val > 0xffff_ffff_ffff_ffffn) {
    throw new OnxValidationError(`${name} out of uint64 range`);
  }
}

function assertInt64(val: bigint, name: string): void {
  const min = -(1n << 63n);
  const max = (1n << 63n) - 1n;
  if (val < min || val > max) {
    throw new OnxValidationError(`${name} out of int64 range`);
  }
}

function putUint64BE(view: DataView, offset: number, val: bigint): number {
  view.setBigUint64(offset, val, false);
  return offset + 8;
}

function putInt64BE(view: DataView, offset: number, val: bigint): number {
  view.setBigInt64(offset, val, false);
  return offset + 8;
}

/**
 * Builds the exact canonical byte payload signed by ML-DSA-65, matching
 * Go `internal/core.(*Transaction).SigningPayload()` byte-for-byte.
 */
export function buildSigningPayload(
  tx: Omit<CanonicalTransaction, 'signature' | 'hash'>,
): Uint8Array {
  assertUint64(tx.chainId, 'chainId');
  assertUint64(tx.nonce, 'nonce');
  assertUint64(tx.amount, 'amount');
  assertUint64(tx.gasLimit, 'gasLimit');
  assertUint64(tx.gasPrice, 'gasPrice');
  assertInt64(tx.timestamp, 'timestamp');
  if (tx.data.length > MAX_TX_DATA_SIZE) {
    throw new OnxValidationError(`tx.data exceeds ${MAX_TX_DATA_SIZE} bytes`);
  }

  const fromBytes = hexToBytes(normalizeAddress(tx.from), ADDRESS_SIZE);
  const toBytes = hexToBytes(normalizeAddress(tx.to), ADDRESS_SIZE);

  const totalLen =
    TX_FIXED_HEADER_SIZE + 4 + tx.data.length + tx.publicKey.length;
  const out = new Uint8Array(totalLen);
  const view = new DataView(out.buffer, out.byteOffset, out.byteLength);

  let off = 0;
  out[off++] = tx.version & 0xff;
  out[off++] = tx.type & 0xff;
  off = putUint64BE(view, off, tx.chainId);
  off = putUint64BE(view, off, tx.nonce);
  out.set(fromBytes, off);
  off += ADDRESS_SIZE;
  out.set(toBytes, off);
  off += ADDRESS_SIZE;
  off = putUint64BE(view, off, tx.amount);
  off = putUint64BE(view, off, tx.gasLimit);
  off = putUint64BE(view, off, tx.gasPrice);
  off = putInt64BE(view, off, tx.timestamp);
  view.setUint32(off, tx.data.length, false);
  off += 4;
  out.set(tx.data, off);
  off += tx.data.length;
  out.set(tx.publicKey, off);
  return out;
}

/**
 * Computes canonical SHA-3-256(SigningPayload || Signature) matching Go `Transaction.ComputeHash()`.
 */
export function computeTransactionHash(
  tx: Omit<CanonicalTransaction, 'hash'>,
  sha3: Sha3_256Fn,
): Uint8Array {
  const payload = buildSigningPayload(tx);
  const digest = sha3([payload, tx.signature]);
  if (digest.length !== HASH_SIZE) {
    throw new OnxValidationError(`SHA-3-256 digest must be ${HASH_SIZE} bytes`);
  }
  return digest;
}

/**
 * Serializes a transaction into the canonical cross-language ONXTX01 binary format
 * matching Go `internal/core.(*Transaction).EncodeCanonicalBinary()` byte-for-byte.
 */
export function encodeCanonicalTransaction(tx: CanonicalTransaction): Uint8Array {
  assertUint64(tx.chainId, 'chainId');
  assertUint64(tx.nonce, 'nonce');
  assertUint64(tx.amount, 'amount');
  assertUint64(tx.gasLimit, 'gasLimit');
  assertUint64(tx.gasPrice, 'gasPrice');
  assertInt64(tx.timestamp, 'timestamp');

  if (tx.data.length > MAX_TX_DATA_SIZE) {
    throw new OnxValidationError(`tx.data exceeds max ${MAX_TX_DATA_SIZE}`);
  }
  if (tx.publicKey.length > PUBLIC_KEY_SIZE) {
    throw new OnxValidationError(`tx.publicKey exceeds max ${PUBLIC_KEY_SIZE}`);
  }
  if (tx.signature.length > SIGNATURE_SIZE) {
    throw new OnxValidationError(`tx.signature exceeds max ${SIGNATURE_SIZE}`);
  }
  if (tx.hash.length !== HASH_SIZE) {
    throw new OnxValidationError(`tx.hash must be exactly ${HASH_SIZE} bytes`);
  }

  const fromBytes = hexToBytes(normalizeAddress(tx.from), ADDRESS_SIZE);
  const toBytes = hexToBytes(normalizeAddress(tx.to), ADDRESS_SIZE);

  const totalLen =
    TX_BINARY_MAGIC_V1.length +
    TX_FIXED_HEADER_SIZE +
    12 +
    tx.data.length +
    tx.publicKey.length +
    tx.signature.length +
    HASH_SIZE;

  const out = new Uint8Array(totalLen);
  const view = new DataView(out.buffer, out.byteOffset, out.byteLength);

  let off = 0;
  out.set(TX_BINARY_MAGIC_V1, off);
  off += TX_BINARY_MAGIC_V1.length;

  out[off++] = tx.version & 0xff;
  out[off++] = tx.type & 0xff;
  off = putUint64BE(view, off, tx.chainId);
  off = putUint64BE(view, off, tx.nonce);
  out.set(fromBytes, off);
  off += ADDRESS_SIZE;
  out.set(toBytes, off);
  off += ADDRESS_SIZE;
  off = putUint64BE(view, off, tx.amount);
  off = putUint64BE(view, off, tx.gasLimit);
  off = putUint64BE(view, off, tx.gasPrice);
  off = putInt64BE(view, off, tx.timestamp);

  view.setUint32(off, tx.data.length, false);
  off += 4;
  out.set(tx.data, off);
  off += tx.data.length;

  view.setUint32(off, tx.publicKey.length, false);
  off += 4;
  out.set(tx.publicKey, off);
  off += tx.publicKey.length;

  view.setUint32(off, tx.signature.length, false);
  off += 4;
  out.set(tx.signature, off);
  off += tx.signature.length;

  out.set(tx.hash, off);
  return out;
}

/**
 * Decodes a canonical ONXTX01 binary transaction with strict bounds and trailing-byte checks.
 */
export function decodeCanonicalTransaction(raw: Uint8Array): CanonicalTransaction {
  const minLen = TX_BINARY_MAGIC_V1.length + TX_FIXED_HEADER_SIZE + 12 + HASH_SIZE;
  if (raw.length < minLen) {
    throw new OnxValidationError('Truncated ONXTX01 binary transaction');
  }
  for (let i = 0; i < TX_BINARY_MAGIC_V1.length; i++) {
    if (raw[i] !== TX_BINARY_MAGIC_V1[i]) {
      throw new OnxValidationError('Invalid ONXTX01 binary magic');
    }
  }

  const view = new DataView(raw.buffer, raw.byteOffset, raw.byteLength);
  let off = TX_BINARY_MAGIC_V1.length;
  const version = raw[off++] ?? 0;
  const type = raw[off++] ?? 0;
  const chainId = view.getBigUint64(off, false);
  off += 8;
  const nonce = view.getBigUint64(off, false);
  off += 8;
  const from = bytesToHex(raw.subarray(off, off + ADDRESS_SIZE), true);
  off += ADDRESS_SIZE;
  const to = bytesToHex(raw.subarray(off, off + ADDRESS_SIZE), true);
  off += ADDRESS_SIZE;
  const amount = view.getBigUint64(off, false);
  off += 8;
  const gasLimit = view.getBigUint64(off, false);
  off += 8;
  const gasPrice = view.getBigUint64(off, false);
  off += 8;
  const timestamp = view.getBigInt64(off, false);
  off += 8;

  const readField = (maxLen: number, fieldName: string): Uint8Array => {
    if (off + 4 > raw.length) {
      throw new OnxValidationError(`Truncated ${fieldName} length`);
    }
    const len = view.getUint32(off, false);
    off += 4;
    if (len > maxLen) {
      throw new OnxValidationError(`${fieldName} length ${len} exceeds max ${maxLen}`);
    }
    if (off + len > raw.length) {
      throw new OnxValidationError(`Truncated ${fieldName} payload`);
    }
    const slice = raw.slice(off, off + len);
    off += len;
    return slice;
  };

  const data = readField(MAX_TX_DATA_SIZE, 'data');
  const publicKey = readField(PUBLIC_KEY_SIZE, 'publicKey');
  const signature = readField(SIGNATURE_SIZE, 'signature');

  if (off + HASH_SIZE !== raw.length) {
    throw new OnxValidationError('Invalid hash size or trailing bytes in ONXTX01 transaction');
  }
  const hash = raw.slice(off, off + HASH_SIZE);

  return {
    version,
    type,
    chainId,
    nonce,
    from,
    to,
    amount,
    gasLimit,
    gasPrice,
    timestamp,
    data,
    publicKey,
    signature,
    hash,
  };
}
