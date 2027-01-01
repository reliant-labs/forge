/**
 * The data-fetching rules every app in this workspace shares: which failures a
 * query retries, that a mutation never retries, which mutation errors raise a
 * toast, and how a query key is hashed. Each app builds its own QueryClient
 * from this in src/lib/query-client.ts.
 *
 * The libraries are passed in rather than imported, so this package depends on
 * nothing and cannot bring a second copy of one into an app's bundle.
 */
import { bigintSafeHashKey } from "./query-key";

export interface QueryPolicyOptions {
  /** `Code` from @connectrpc/connect. */
  Code: {
    Aborted: number;
    DeadlineExceeded: number;
    ResourceExhausted: number;
    Unauthenticated: number;
    Unavailable: number;
  };
  /** `ConnectError` from @connectrpc/connect. */
  ConnectError: abstract new (...args: never[]) => { code: number };
  /** `normalizeError` from the web runtime's portable /interceptors entry. */
  normalizeError: (err: unknown) => { message: string };
  /** The app's toast, for a mutation that failed. */
  onToast: (toast: { message: string; variant: "error" }) => void;
}

const FALLBACK_MESSAGE = "Something went wrong. Please try again.";

export function createQueryPolicy({
  Code,
  ConnectError,
  normalizeError,
  onToast,
}: QueryPolicyOptions) {
  /** Connect codes worth retrying — transient failures only. */
  const retryableCodes = new Set<number>([
    Code.Unavailable,
    Code.DeadlineExceeded,
    Code.Aborted,
    Code.ResourceExhausted,
  ]);

  // normalizeError reports "Unknown error" for null / undefined / non-Error
  // values; the user-facing copy for that case is the generic retry prompt.
  function userFacingMessage(err: unknown): string {
    const message = normalizeError(err).message;
    return !message || message === "Unknown error" ? FALLBACK_MESSAGE : message;
  }

  // True only for transient failures: the runtime's normalized error (carries
  // `.retryable`), a raw ConnectError, or a bare network TypeError. A 4xx
  // (not_found / permission_denied / invalid_argument) is never retried.
  function isRetryable(err: unknown): boolean {
    if (err && typeof err === "object" && "retryable" in err) {
      return Boolean((err as { retryable?: unknown }).retryable);
    }
    if (err instanceof ConnectError) return retryableCodes.has(err.code);
    return err instanceof TypeError;
  }

  return {
    /** The MutationCache onError: the one place a failed mutation toasts. */
    onMutationError: (
      error: unknown,
      _variables: unknown,
      _context: unknown,
      mutation: { meta?: { silenceErrorToast?: unknown } },
    ): void => {
      if (mutation.meta?.silenceErrorToast) return;
      // An Unauthenticated failure is a lapsed session, not an error the user
      // can act on here: the app is on its way to sign-in.
      if (error instanceof ConnectError && error.code === Code.Unauthenticated) return;
      onToast({ message: userFacingMessage(error), variant: "error" });
    },
    /**
     * React Query is the single retry owner: queries retry transient failures
     * up to twice, mutations never retry. A mutation fired while offline runs
     * now and fails (`networkMode: "always"`) instead of being paused and
     * replayed later; queries stay "online", so they pause and resume.
     */
    defaultOptions: {
      queries: {
        staleTime: 30_000,
        gcTime: 5 * 60_000,
        retry: (failureCount: number, error: unknown): boolean =>
          failureCount < 2 && isRetryable(error),
        retryDelay: (attempt: number): number => Math.min(200 * 2 ** attempt, 4_000),
        refetchOnWindowFocus: false,
        queryKeyHashFn: bigintSafeHashKey,
      },
      mutations: {
        retry: 0,
        networkMode: "always" as const,
      },
    },
  };
}
