import type { Provider } from "../types.js";

export function defineProvider<I = unknown>(provider: Provider<I>): Provider<I> {
  return provider;
}
