class ValidationError(ValueError):
    """Raised when request, question, chunk, threshold, or config validation fails."""


class AdapterError(RuntimeError):
    """Raised when an upstream model adapter returns an error response."""

    def __init__(
        self,
        message: str = "adapter_error",
        *,
        status_code: int,
        body: str = "",
        retry_after_ms: float | None = None,
    ) -> None:
        super().__init__(message)
        self.status_code = status_code
        self.body = body
        self.retry_after_ms = retry_after_ms


class AdapterProtocolError(RuntimeError):
    """Raised when a model adapter returns a malformed or incomplete response."""

    def __init__(self, message: str = "adapter_protocol_error") -> None:
        super().__init__(message)
