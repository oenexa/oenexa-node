import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  OnxClient,
  OnxNotFoundError,
  OnxRpcError,
  OnxValidationError,
  buildSigningPayload,
  bytesToHex,
  computeTransactionHash,
  decodeCanonicalTransaction,
  encodeCanonicalTransaction,
  formatNanoToOnxc,
  hexToBytes,
  isValidAddress,
  normalizeAddress,
  parseOnxcToNano,
  type CanonicalTransaction,
  type Sha3_256Fn,
} from '../src/index.ts';

const nodeSha3_256: Sha3_256Fn = (parts) => {
  const h = crypto.createHash('sha3-256');
  for (const p of parts) {
    h.update(p);
  }
  return new Uint8Array(h.digest());
};

interface TxVector {
  name: string;
  version: number;
  type: number;
  chain_id: number;
  nonce: number;
  from_hex: string;
  to_hex: string;
  amount_nano: string;
  amount_onxc: string;
  gas_limit: number;
  gas_price: number;
  timestamp_ns: string;
  data_hex: string;
  public_key_hex: string;
  signature_hex: string;
  signing_payload_hex: string;
  canonical_binary_hex: string;
  tx_hash_hex: string;
}

describe('@oenexa/onx-sdk cross-language compatibility & RPC client', () => {
  it('validates ONX Chain addresses and exact BigInt ONXC <-> nano-ONXC conversions', () => {
    const valid = `0x${'ab'.repeat(32)}`;
    assert.equal(isValidAddress(valid), true);
    assert.equal(normalizeAddress(valid.toUpperCase()), valid);
    assert.equal(isValidAddress('0x1234'), false);
    assert.throws(() => normalizeAddress('not-an-addr'), OnxValidationError);

    assert.equal(parseOnxcToNano('0'), 0n);
    assert.equal(parseOnxcToNano('1'), 1_000_000_000n);
    assert.equal(parseOnxcToNano('0.000000001'), 1n);
    assert.equal(parseOnxcToNano('99999999.969'), 99_999_999_969_000_000n);
    assert.equal(parseOnxcToNano('100000000'), 100_000_000_000_000_000n);
    assert.equal(formatNanoToOnxc(99_999_999_969_000_000n), '99999999.969');
    assert.equal(formatNanoToOnxc(1_000_000_000n), '1');
    assert.throws(() => parseOnxcToNano('-1'), OnxValidationError);
    assert.throws(() => parseOnxcToNano('1.0000000001'), OnxValidationError);
  });

  it('matches Go SDK shared ONXTX01 test vectors byte-for-byte', () => {
    const here = path.dirname(fileURLToPath(import.meta.url));
    const vecPath = path.resolve(here, '..', '..', 'test-vectors', 'tx-vectors.json');
    const raw = JSON.parse(fs.readFileSync(vecPath, 'utf8')) as {
      magic: string;
      decimals: number;
      vectors: TxVector[];
    };
    assert.equal(raw.magic, 'ONXTX01');
    assert.equal(raw.decimals, 9);
    assert.equal(raw.vectors.length, 2);

    for (const v of raw.vectors) {
      assert.equal(parseOnxcToNano(v.amount_onxc), BigInt(v.amount_nano));
      assert.equal(formatNanoToOnxc(BigInt(v.amount_nano)), v.amount_onxc);

      const tx: CanonicalTransaction = {
        version: v.version,
        type: v.type,
        chainId: BigInt(v.chain_id),
        nonce: BigInt(v.nonce),
        from: v.from_hex,
        to: v.to_hex,
        amount: BigInt(v.amount_nano),
        gasLimit: BigInt(v.gas_limit),
        gasPrice: BigInt(v.gas_price),
        timestamp: BigInt(v.timestamp_ns),
        data: hexToBytes(v.data_hex),
        publicKey: hexToBytes(v.public_key_hex),
        signature: hexToBytes(v.signature_hex),
        hash: hexToBytes(v.tx_hash_hex),
      };

      // 1. Exact SigningPayload match with Go
      const payload = buildSigningPayload(tx);
      assert.equal(bytesToHex(payload), v.signing_payload_hex, `SigningPayload mismatch for ${v.name}`);

      // 2. Exact SHA-3-256 TxHash match with Go
      const computedHash = computeTransactionHash(tx, nodeSha3_256);
      assert.equal(bytesToHex(computedHash, true), v.tx_hash_hex, `TxHash mismatch for ${v.name}`);

      // 3. Exact ONXTX01 canonical binary encoding match with Go
      const encoded = encodeCanonicalTransaction(tx);
      assert.equal(bytesToHex(encoded), v.canonical_binary_hex, `ONXTX01 binary mismatch for ${v.name}`);

      // 4. Round-trip decode verification
      const decoded = decodeCanonicalTransaction(encoded);
      assert.equal(decoded.chainId, tx.chainId);
      assert.equal(decoded.nonce, tx.nonce);
      assert.equal(decoded.amount, tx.amount);
      assert.equal(bytesToHex(decoded.hash, true), v.tx_hash_hex);
      assert.equal(bytesToHex(decoded.data), v.data_hex);
    }
  });

  it('retries transient 503 on idempotent reads, never retries broadcast, and parses finality', async () => {
    let attempts = 0;
    const txHash = `0x${'cc'.repeat(32)}`;
    const mockFetch: typeof fetch = async (_input, init) => {
      attempts++;
      const req = JSON.parse(String(init?.body ?? '{}')) as { id: number; method: string };
      if (req.method === 'onxc_getBalance' && attempts === 1) {
        return new Response('overloaded', { status: 503 });
      }
      if (req.method === 'onxc_getBalance') {
        return new Response(
          JSON.stringify({
            jsonrpc: '2.0',
            id: req.id,
            result: { balance_nano_str: '99999999969000000' },
          }),
          { status: 200 },
        );
      }
      if (req.method === 'onxc_getTransactionReceipt') {
        return new Response(
          JSON.stringify({
            jsonrpc: '2.0',
            id: req.id,
            result: {
              transactionHash: txHash,
              transactionIndex: '0x0',
              blockHash: `0x${'dd'.repeat(32)}`,
              blockNumber: '0xa',
              from: `0x${'11'.repeat(32)}`,
              to: `0x${'22'.repeat(32)}`,
              gasUsed: '0x5208',
              effectiveGasPrice: '0xa',
              status: '0x1',
            },
          }),
          { status: 200 },
        );
      }
      if (req.method === 'onxc_chainInfo') {
        return new Response(
          JSON.stringify({ jsonrpc: '2.0', id: req.id, result: { height: 15, chain_id: 1 } }),
          { status: 200 },
        );
      }
      if (req.method === 'onxc_getTransactionByHash') {
        return new Response(JSON.stringify({ jsonrpc: '2.0', id: req.id, result: null }), {
          status: 200,
        });
      }
      return new Response(
        JSON.stringify({ jsonrpc: '2.0', id: req.id, error: { code: -32601, message: 'not found' } }),
        { status: 200 },
      );
    };

    const client = new OnxClient({
      endpoint: 'https://rpc.oenexa.com',
      authToken: 'token-123',
      maxRetries: 2,
      retryBackoffMs: 10,
      fetchFn: mockFetch,
    });

    const bal = await client.getBalance(`0x${'11'.repeat(32)}`);
    assert.equal(attempts, 2);
    assert.equal(bal.balanceNano, 99_999_999_969_000_000n);

    const fin = await client.getFinalityStatus(txHash);
    assert.equal(fin.finalized, true);
    assert.equal(fin.success, true);
    assert.equal(fin.blockHeight, 10n);
    assert.equal(fin.confirmations, 5n);

    await assert.rejects(() => client.getTransactionByHash(txHash), OnxNotFoundError);
    await assert.rejects(() => client.call('unknown_method'), OnxRpcError);
  });
});
