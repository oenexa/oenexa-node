export class OnxSdkError extends Error {
  public readonly code: string;

  constructor(code: string, message: string) {
    super(message);
    this.name = new.target.name;
    this.code = code;
  }
}

export class OnxValidationError extends OnxSdkError {
  constructor(message: string) {
    super('VALIDATION_ERROR', message);
  }
}

export class OnxNotFoundError extends OnxSdkError {
  constructor(message = 'Requested resource was not found') {
    super('NOT_FOUND', message);
  }
}

export class OnxTimeoutError extends OnxSdkError {
  constructor(message = 'Operation timed out') {
    super('TIMEOUT', message);
  }
}

export class OnxRpcError extends OnxSdkError {
  public readonly rpcCode: number;
  public readonly httpStatus: number | undefined;

  constructor(rpcCode: number, message: string, httpStatus?: number) {
    super('RPC_ERROR', message);
    this.rpcCode = rpcCode;
    this.httpStatus = httpStatus;
  }
}
