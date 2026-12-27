export {
  OnxSdkError,
  OnxValidationError,
  OnxNotFoundError,
  OnxTimeoutError,
  OnxRpcError,
} from './errors.ts';

export {
  ADDRESS_SIZE,
  HASH_SIZE,
  stripHexPrefix,
  isValidAddress,
  normalizeAddress,
  normalizeHash,
  hexToBytes,
  bytesToHex,
} from './address.ts';

export {
  ONXC_DECIMALS,
  NANO_PER_ONXC,
  MAX_SUPPLY_ONXC,
  MAX_SUPPLY_NANO,
  MAX_UINT64,
  parseOnxcToNano,
  formatNanoToOnxc,
} from './amount.ts';

export {
  TX_BINARY_MAGIC_V1,
  PROTOCOL_VERSION,
  PUBLIC_KEY_SIZE,
  SIGNATURE_SIZE,
  MAX_TX_DATA_SIZE,
  TX_FIXED_HEADER_SIZE,
  TxType,
  buildSigningPayload,
  computeTransactionHash,
  encodeCanonicalTransaction,
  decodeCanonicalTransaction,
} from './tx.ts';
export type { TxTypeCode, CanonicalTransaction, Sha3_256Fn } from './tx.ts';

export { signCanonicalTransaction, decodeWasmRawTxHex } from './wallet.ts';
export type { OnxSigner, WasmWalletBridge } from './wallet.ts';

export { MAINNET_CONFIG, TESTNET_CONFIG, OnxClient } from './client.ts';
export type {
  NetworkConfig,
  ClientOptions,
  ChainInfo,
  BalanceDetail,
  FeeEstimate,
  TransactionReceipt,
  FinalityStatus,
} from './client.ts';
