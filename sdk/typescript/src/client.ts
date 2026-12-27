import { bytesToHex, normalizeAddress, normalizeHash } from './address.ts';
import { OnxNotFoundError, OnxRpcError, OnxTimeoutError, OnxValidationError } from './errors.ts';
import type { CanonicalTransaction } from './tx.ts';
import { encodeCanonicalTransaction } from './tx.ts';

export interface NetworkConfig {
  readonly name: string;
  readonly chainId: bigint;
  readonly rpcEndpoint: string;
  readonly explorerUrl: string;
  readonly currencySymbol: 'ONXC';
  readonly decimals: 9;
}

export const MAINNET_CONFIG: NetworkConfig = {
  name: 'mainnet',
  chainId: 1n,
  rpcEndpoint: 'https://rpc.oenexa.com',
  explorerUrl: 'https://explorer.oenexa.com',
  currencySymbol: 'ONXC',
  decimals: 9,
};

export const TESTNET_CONFIG: NetworkConfig = {
  name: 'testnet',
  chainId: 2n,
  rpcEndpoint: 'http://127.0.0.1:8545',
  explorerUrl: 'http://127.0.0.1:5173',
  currencySymbol: 'ONXC',
  decimals: 9,
};

export interface ClientOptions {
  readonly endpoint: string;
  readonly authToken?: string;
  readonly timeoutMs?: number;
  readonly maxRetries?: number;
  readonly retryBackoffMs?: number;
  readonly fetchFn?: typeof fetch;
}

export interface ChainInfo {
  readonly chain_id: number;
  readonly height: number;
  readonly tip_hash: string;
  readonly validators: number;
  readonly validator_addr: string;
  readonly round: number;
  readonly mempool_len: number;
  readonly base_fee: number;
  readonly gas_limit: number;
  readonly peer_count: number;
}

export interface BalanceDetail {
  readonly address: string;
  readonly balanceNano: bigint;
}

export interface FeeEstimate {
  readonly base_fee: number;
  readonly ultra_low_tip: number;
  readonly standard_tip: number;
  readonly fast_tip: number;
  readonly transfer_standard_nano_onxc: number;
}

export interface TransactionReceipt {
  readonly transactionHash: string;
  readonly transactionIndex: string;
  readonly blockHash: string;
  readonly blockNumber: string;
  readonly from: string;
  readonly to: string;
  readonly gasUsed: string;
  readonly effectiveGasPrice: string;
  readonly status: string;
  readonly error?: string;
}

export interface FinalityStatus {
  readonly txHash: string;
  readonly finalized: boolean;
  readonly success: boolean;
  readonly blockHeight: bigint;
  readonly blockHash: string;
  readonly confirmations: bigint;
  readonly receipt: TransactionReceipt | null;
}

interface JsonRpcEnvelope<T> {
  readonly jsonrpc?: string;
  readonly id?: number;
  readonly result?: T;
  readonly error?: { readonly code: number; readonly message: string };
}

const IDEMPOTENT_READ_METHODS = new Set<string>([
  'onxc_chainInfo',
  'onxc_getBalance',
  'onxc_getTransactionCount',
  'onxc_blockByHeight',
  'onxc_blockByHash',
  'onxc_getTransactionByHash',
  'onxc_getTransactionReceipt',
  'onxc_getAddressTransactions',
  'onxc_feeEstimate',
  'onxc_getCirculatingSupply',
  'onxc_verifyPayment',
]);

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

export class OnxClient {
  private readonly endpoint: string;
  private readonly authToken: string | undefined;
  private readonly timeoutMs: number;
  private readonly maxRetries: number;
  private readonly retryBackoffMs: number;
  private readonly fetchFn: typeof fetch;
  private reqId = 1;

  constructor(options: ClientOptions) {
    const trimmed = options.endpoint.trim();
    let parsed: URL;
    try {
      parsed = new URL(trimmed);
    } catch {
      throw new OnxValidationError(`Invalid RPC endpoint URL: "${options.endpoint}"`);
    }
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      throw new OnxValidationError('RPC endpoint must use http:// or https://');
    }
    this.endpoint = trimmed;
    this.authToken = options.authToken?.trim() || undefined;
    this.timeoutMs = options.timeoutMs ?? 15_000;
    this.maxRetries = Math.max(0, options.maxRetries ?? 2);
    this.retryBackoffMs = Math.max(10, options.retryBackoffMs ?? 200);
    this.fetchFn = options.fetchFn ?? globalThis.fetch;
  }

  public async call<T>(method: string, params: readonly unknown[] = []): Promise<T> {
    const attempts = IDEMPOTENT_READ_METHODS.has(method) ? 1 + this.maxRetries : 1;
    let lastError: unknown;

    for (let attempt = 0; attempt < attempts; attempt++) {
      if (attempt > 0) {
        await sleep(this.retryBackoffMs * 2 ** (attempt - 1));
      }
      try {
        return await this.callOnce<T>(method, params);
      } catch (err) {
        lastError = err;
        const isRetryableHttp =
          err instanceof OnxRpcError &&
          err.httpStatus !== undefined &&
          (err.httpStatus >= 500 || err.httpStatus === 429);
        const isNetworkErr = !(err instanceof OnxRpcError) && !(err instanceof OnxNotFoundError);
        if (attempt + 1 >= attempts || (!isRetryableHttp && !isNetworkErr)) {
          throw err;
        }
      }
    }
    throw lastError;
  }

  private async callOnce<T>(method: string, params: readonly unknown[]): Promise<T> {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), this.timeoutMs);
    const headers: Record<string, string> = { 'Content-Type': 'application/json' };
    if (this.authToken) {
      headers.Authorization = `Bearer ${this.authToken}`;
    }

    let response: Response;
    try {
      response = await this.fetchFn(this.endpoint, {
        method: 'POST',
        headers,
        body: JSON.stringify({
          jsonrpc: '2.0',
          id: this.reqId++,
          method,
          params,
        }),
        signal: controller.signal,
      });
    } catch (err) {
      if (err instanceof Error && err.name === 'AbortError') {
        throw new OnxTimeoutError(`RPC request ${method} timed out after ${this.timeoutMs}ms`);
      }
      throw err;
    } finally {
      clearTimeout(timer);
    }

    if (!response.ok) {
      const text = (await response.text()).trim();
      throw new OnxRpcError(0, text || `HTTP ${response.status}`, response.status);
    }

    const envelope = (await response.json()) as JsonRpcEnvelope<T>;
    if (envelope.error) {
      throw new OnxRpcError(envelope.error.code, envelope.error.message, response.status);
    }
    if (envelope.result === undefined || envelope.result === null) {
      throw new OnxNotFoundError(`Method ${method} returned null`);
    }
    return envelope.result;
  }

  public getChainInfo(): Promise<ChainInfo> {
    return this.call<ChainInfo>('onxc_chainInfo');
  }

  public async getBalance(address: string): Promise<BalanceDetail> {
    const norm = normalizeAddress(address);
    const res = await this.call<{
      balance_nano_str?: string;
      balance_nano_onxc?: number | string;
    }>('onxc_getBalance', [norm]);
    const raw = res.balance_nano_str ?? String(res.balance_nano_onxc ?? '0');
    return { address: norm, balanceNano: BigInt(raw) };
  }

  public async getNonce(address: string): Promise<bigint> {
    const norm = normalizeAddress(address);
    const res = await this.call<{ nonce: number | string }>('onxc_getTransactionCount', [norm]);
    return BigInt(res.nonce);
  }

  public getFeeEstimate(): Promise<FeeEstimate> {
    return this.call<FeeEstimate>('onxc_feeEstimate');
  }

  public getBlockByHeight<T = Record<string, unknown>>(height: bigint | number): Promise<T> {
    return this.call<T>('onxc_blockByHeight', [Number(height)]);
  }

  public getTransactionByHash<T = Record<string, unknown>>(txHash: string): Promise<T> {
    return this.call<T>('onxc_getTransactionByHash', [normalizeHash(txHash)]);
  }

  public getTransactionReceipt(txHash: string): Promise<TransactionReceipt> {
    return this.call<TransactionReceipt>('onxc_getTransactionReceipt', [normalizeHash(txHash)]);
  }

  public async sendRawTransaction(txOrHex: CanonicalTransaction | string): Promise<string> {
    const rawHex =
      typeof txOrHex === 'string'
        ? txOrHex
        : bytesToHex(encodeCanonicalTransaction(txOrHex), true);
    const res = await this.call<{ tx_hash: string }>('onxc_sendRawTransaction', [rawHex]);
    return normalizeHash(res.tx_hash);
  }

  public async getFinalityStatus(txHash: string): Promise<FinalityStatus> {
    const norm = normalizeHash(txHash);
    let receipt: TransactionReceipt;
    try {
      receipt = await this.getTransactionReceipt(norm);
    } catch (err) {
      if (err instanceof OnxNotFoundError) {
        return {
          txHash: norm,
          finalized: false,
          success: false,
          blockHeight: 0n,
          blockHash: '',
          confirmations: 0n,
          receipt: null,
        };
      }
      throw err;
    }
    const blockHeight = BigInt(receipt.blockNumber);
    const info = await this.getChainInfo();
    const head = BigInt(info.height);
    const confirmations = head > blockHeight ? head - blockHeight : 0n;
    return {
      txHash: norm,
      finalized: true,
      success: receipt.status.toLowerCase() === '0x1',
      blockHeight,
      blockHash: receipt.blockHash,
      confirmations,
      receipt,
    };
  }

  public async waitForFinality(
    txHash: string,
    pollIntervalMs = 500,
    timeoutMs = 30_000,
  ): Promise<FinalityStatus> {
    const deadline = Date.now() + timeoutMs;
    while (true) {
      const status = await this.getFinalityStatus(txHash);
      if (status.finalized) {
        return status;
      }
      if (Date.now() >= deadline) {
        throw new OnxTimeoutError(`Transaction ${txHash} not finalized within ${timeoutMs}ms`);
      }
      await sleep(pollIntervalMs);
    }
  }
}
