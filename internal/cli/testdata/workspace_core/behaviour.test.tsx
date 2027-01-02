// What an app gets from its src/lib facades over packages/core: the same
// behaviour as the self-contained files, with the state belonging to the app.
import { Code, ConnectError } from "@connectrpc/connect";
import { MutationObserver, onlineManager, QueryObserver } from "@tanstack/react-query";
import { act, cleanup, render } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { createStatusVariants } from "@shop/core/format";

import { EventBusProvider } from "@/lib/event-context";
import { emitAuthExpired, emitToast, EventBus, getEventBus, initEventBus } from "@/lib/events";
import { enumBadgeVariant, formatValue, registerStatusVariants } from "@/lib/format-utils";
import { bigintSafeHashKey, queryClient } from "@/lib/query-client";
import { useEvent, useEventBus } from "@/lib/use-event";

afterEach(() => {
  cleanup();
  queryClient.clear();
  onlineManager.setOnline(true);
});

describe("the event bus", () => {
  // First in the file: the bus does not exist yet.
  it("drops toast and auth signals before it exists, and refuses the getter", () => {
    expect(() => emitToast({ message: "early" })).not.toThrow();
    expect(() => emitAuthExpired()).not.toThrow();
    expect(() => getEventBus()).toThrow(/not initialized/);
  });

  it("is one instance of this app's EventBus", () => {
    const bus = initEventBus();
    expect(bus).toBeInstanceOf(EventBus);
    expect(initEventBus()).toBe(bus);
    expect(getEventBus()).toBe(bus);
    const seen: string[] = [];
    const off = bus.on("toast:show", (toast) => seen.push(toast.message));
    emitToast({ message: "hello" });
    off();
    emitToast({ message: "gone" });
    expect(seen).toEqual(["hello"]);
  });

  it("hands useEvent the latest committed handler and unsubscribes on unmount", () => {
    const seen: string[] = [];
    function Listener({ tag }: { tag: string }) {
      useEvent("navigate", ({ path }) => seen.push(`${tag}:${path}`));
      return null;
    }
    const inProvider = (child: ReactNode) => createElement(EventBusProvider, null, child);
    const view = render(inProvider(createElement(Listener, { tag: "first" })));
    view.rerender(inProvider(createElement(Listener, { tag: "second" })));
    act(() => getEventBus().emit("navigate", { path: "/a" }));
    view.unmount();
    getEventBus().emit("navigate", { path: "/b" });
    expect(seen).toEqual(["second:/a"]);
  });

  it("requires the provider", () => {
    function Bare() {
      useEventBus();
      return null;
    }
    vi.spyOn(console, "error").mockImplementation(() => {});
    expect(() => render(createElement(Bare))).toThrow(/within <EventBusProvider>/);
    vi.restoreAllMocks();
  });
});

describe("the query client", () => {
  async function fail(error: unknown, meta?: { silenceErrorToast?: boolean }) {
    const toasts: string[] = [];
    const off = initEventBus().on("toast:show", (toast) => toasts.push(toast.message));
    const mutationFn = vi.fn(async () => {
      throw error;
    });
    await new MutationObserver(queryClient, { mutationFn, meta }).mutate().catch(() => {});
    off();
    return { toasts, calls: mutationFn.mock.calls.length };
  }

  it("toasts a failed mutation once and never retries it", async () => {
    expect(await fail(new ConnectError("disk is full", Code.Unavailable))).toEqual({
      toasts: ["disk is full"],
      calls: 1,
    });
    expect((await fail(undefined)).toasts).toEqual(["Something went wrong. Please try again."]);
  });

  it("stays quiet for a silenced or unauthenticated mutation", async () => {
    const silenced = await fail(new ConnectError("no", Code.Internal), { silenceErrorToast: true });
    expect(silenced.toasts).toEqual([]);
    expect((await fail(new ConnectError("who", Code.Unauthenticated))).toasts).toEqual([]);
  });

  it("runs an offline mutation now rather than replaying it later", async () => {
    onlineManager.setOnline(false);
    expect((await fail(new TypeError("offline"))).calls).toBe(1);
  });

  async function attempts(error: unknown): Promise<number> {
    const queryFn = vi.fn(async (): Promise<string> => {
      throw error;
    });
    const observer = new QueryObserver(queryClient, { queryKey: [String(error)], queryFn });
    await new Promise<void>((resolve) => {
      const off = observer.subscribe((result) => {
        if (result.isError) {
          off();
          resolve();
        }
      });
    });
    return queryFn.mock.calls.length;
  }

  it("retries a transient read twice and a refused one never", async () => {
    expect(await attempts(new ConnectError("busy", Code.Unavailable))).toBe(3);
    expect(await attempts(new ConnectError("no such thing", Code.NotFound))).toBe(1);
  });

  it("hashes bigint keys", () => {
    expect(queryClient.getDefaultOptions().queries?.queryKeyHashFn).toBe(bigintSafeHashKey);
    expect(bigintSafeHashKey([1n])).not.toBe(bigintSafeHashKey(["1"]));
  });
});

describe("formatting", () => {
  it("keeps a registered status to this app's registry", () => {
    const other = createStatusVariants();
    registerStatusVariants({ shipped_to_moon: "success" });
    expect(enumBadgeVariant("shipped_to_moon")).toBe("success");
    expect(other.enumBadgeVariant("shipped_to_moon")).toBe("neutral");
    expect(formatValue(true)).toBe("Yes");
  });
});
