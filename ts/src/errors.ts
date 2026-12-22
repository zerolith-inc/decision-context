export class ValidationError extends Error {
  override name = "ValidationError";
}

export class AdapterConfigError extends Error {
  override name = "AdapterConfigError";
}

export class AdapterProtocolError extends Error {
  override name = "AdapterProtocolError";
}

export interface AdapterErrorInit {
  status: number;
  body?: string;
  retryAfterMs?: number;
}

export class AdapterError extends Error {
  override name = "AdapterError";
  readonly status: number;
  readonly body: string;
  readonly retryAfterMs?: number;

  constructor(message: string, init: AdapterErrorInit) {
    super(message);
    this.status = init.status;
    this.body = init.body ?? "";
    this.retryAfterMs = init.retryAfterMs;
  }
}
