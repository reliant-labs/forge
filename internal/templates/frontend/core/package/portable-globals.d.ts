/**
 * The runtime globals this package may use: the ones a browser, React Native
 * (Hermes) and Node all have.
 *
 * tsconfig.json loads no browser lib, so this list is the whole of it. Naming
 * anything else — `window`, `document`, `location`, `indexedDB`,
 * `localStorage`, `navigator` — fails this package's `typecheck` (which
 * `forge lint` runs), although an app that bundles the package would compile
 * it. Keep such code in the app, or pass what it needs in as an argument.
 *
 * Add a declaration only for something all three runtimes have. Only this
 * package's typecheck reads the file; each app types these globals itself.
 */

interface AbortSignal {
  readonly aborted: boolean;
  readonly reason: any;
  onabort: ((this: AbortSignal, event: unknown) => any) | null;
  addEventListener(
    type: "abort",
    listener: (event: unknown) => void,
    options?: { once?: boolean },
  ): void;
  removeEventListener(type: "abort", listener: (event: unknown) => void): void;
  throwIfAborted(): void;
}
declare var AbortSignal: {
  prototype: AbortSignal;
  any(signals: AbortSignal[]): AbortSignal;
  timeout(milliseconds: number): AbortSignal;
};

interface AbortController {
  readonly signal: AbortSignal;
  abort(reason?: any): void;
}
declare var AbortController: {
  prototype: AbortController;
  new (): AbortController;
};

type HeadersInit = [string, string][] | Record<string, string> | Headers;
type ForEachHeader = (value: string, key: string, parent: Headers) => void;
interface Headers {
  append(name: string, value: string): void;
  delete(name: string): void;
  get(name: string): string | null;
  has(name: string): boolean;
  set(name: string, value: string): void;
  forEach(callback: ForEachHeader): void;
  entries(): IterableIterator<[string, string]>;
  keys(): IterableIterator<string>;
  values(): IterableIterator<string>;
  [Symbol.iterator](): IterableIterator<[string, string]>;
}
declare var Headers: {
  prototype: Headers;
  new (init?: HeadersInit): Headers;
};

interface RequestInit {
  method?: string;
  headers?: HeadersInit;
  body?: string | ArrayBuffer | ArrayBufferView | null;
  signal?: AbortSignal | null;
  credentials?: "include" | "omit" | "same-origin";
}
interface Response {
  readonly ok: boolean;
  readonly status: number;
  readonly statusText: string;
  readonly headers: Headers;
  readonly url: string;
  arrayBuffer(): Promise<ArrayBuffer>;
  json(): Promise<any>;
  text(): Promise<string>;
  clone(): Response;
}
type FetchInput = string | URL;
declare function fetch(url: FetchInput, init?: RequestInit): Promise<Response>;

declare var console: {
  debug(...data: unknown[]): void;
  error(...data: unknown[]): void;
  info(...data: unknown[]): void;
  log(...data: unknown[]): void;
  warn(...data: unknown[]): void;
};

declare function setTimeout(handler: () => void, timeout?: number): number;
declare function clearTimeout(id: number | undefined): void;
declare function setInterval(handler: () => void, timeout?: number): number;
declare function clearInterval(id: number | undefined): void;

type SearchParamsInit = string | [string, string][] | Record<string, string>;
type ForEachParam = (value: string, key: string, of: URLSearchParams) => void;
interface URLSearchParams {
  append(name: string, value: string): void;
  delete(name: string): void;
  get(name: string): string | null;
  getAll(name: string): string[];
  has(name: string): boolean;
  set(name: string, value: string): void;
  toString(): string;
  forEach(callback: ForEachParam): void;
  [Symbol.iterator](): IterableIterator<[string, string]>;
}
declare var URLSearchParams: {
  prototype: URLSearchParams;
  new (init?: SearchParamsInit): URLSearchParams;
};

interface URL {
  readonly origin: string;
  readonly searchParams: URLSearchParams;
  hash: string;
  host: string;
  hostname: string;
  href: string;
  pathname: string;
  port: string;
  protocol: string;
  search: string;
  toString(): string;
}
declare var URL: {
  prototype: URL;
  new (url: string | URL, base?: string | URL): URL;
};

declare function queueMicrotask(callback: () => void): void;
declare function atob(data: string): string;
declare function btoa(data: string): string;
