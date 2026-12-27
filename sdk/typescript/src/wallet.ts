import type { CanonicalTransaction, Sha3_256Fn } from './tx.ts';
import { buildSigningPayload, computeTransactionHash, encodeCanonicalTransaction } from './tx.ts';
import { bytesToHex, hexToBytes, normalizeAddress } from './address.ts';
import { OnxValidationError } from './errors.ts';

/**
 * Offline or browser-WASM ML-DSA-65 signer contract (matches cmd/onx-wallet-wasm/wallet_bridge.go
 * or air-gapped HSM/KMS signing adapters).
 */
export interface OnxSigner {
  readonly address: string;
  readonly publicKey: Uint8Array;
  signPayload(payload: Uint8Array): Promise<Uint8Array>;
}

/**
 * Browser WASM wallet bridge interface exposed by onx-wallet.wasm (globalThis).
 */
export interface WasmWalletBridge {
  onxGenerateWallet?: () => { address: string; publicKey: string; privateKey: string };
  onxSignTransfer?: (
    privateKeyHex: string,
    toHex: string,
    amountNano: string,
    nonce: number,
    gasPrice: number,
    chainId: number,
  ) => { txHash: string; rawTxHex: string; error?: string };
}

/**
 * Signs an unsigned CanonicalTransaction via an abstract OnxSigner and encodes it in
 * canonical ONXTX01 wire format ready for `onxc_sendRawTransaction`.
 */
export async function signCanonicalTransaction(
  unsignedTx: Omit<CanonicalTransaction, 'publicKey' | 'signature' | 'hash'>,
  signer: OnxSigner,
  sha3: Sha3_256Fn,
): Promise<{ tx: CanonicalTransaction; rawHex: string; txHash: string }> {
  const fromNorm = normalizeAddress(unsignedTx.from);
  const signerAddr = normalizeAddress(signer.address);
  if (fromNorm !== signerAddr) {
    throw new OnxValidationError(`Transaction sender ${fromNorm} does not match signer ${signerAddr}`);
  }
  const unsignedWithPub = {
    ...unsignedTx,
    from: fromNorm,
    to: normalizeAddress(unsignedTx.to),
    publicKey: signer.publicKey,
  };
  const payload = buildSigningPayload(unsignedWithPub);
  const signature = await signer.signPayload(payload);
  const hash = computeTransactionHash({ ...unsignedWithPub, signature }, sha3);
  const tx: CanonicalTransaction = {
    ...unsignedWithPub,
    signature,
    hash,
  };
  const rawBytes = encodeCanonicalTransaction(tx);
  return {
    tx,
    rawHex: bytesToHex(rawBytes, true),
    txHash: bytesToHex(hash, true),
  };
}

export function decodeWasmRawTxHex(rawHex: string): Uint8Array {
  return hexToBytes(rawHex);
}
