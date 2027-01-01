/**
 * The React binding of an app's event bus. Each app calls createEventHooks once,
 * in its src/lib/use-event.ts, so the context belongs to that app.
 *
 * React is passed in rather than imported, so this package depends on nothing
 * and cannot bring a second copy of React into an app's bundle.
 */
import type * as React from "react";

/** The part of the event bus the hooks use. */
export interface EventSource<Events> {
  on<K extends keyof Events>(event: K, handler: (payload: Events[K]) => void): () => void;
}

export type ReactHooks = Pick<
  typeof React,
  "createContext" | "useContext" | "useEffect" | "useRef"
>;

export function createEventHooks<Events extends object, Bus extends EventSource<Events>>({
  createContext,
  useContext,
  useEffect,
  useRef,
}: ReactHooks) {
  const EventBusContext = createContext<Bus | null>(null);

  function useEventBus(): Bus {
    const bus = useContext(EventBusContext);
    if (!bus) {
      throw new Error("useEventBus must be used within <EventBusProvider>");
    }
    return bus;
  }

  /**
   * Subscribe to an event with automatic cleanup on unmount.
   */
  function useEvent<K extends keyof Events>(
    event: K,
    handler: (payload: Events[K]) => void,
  ): void {
    const bus = useEventBus();

    // The ref holds the LATEST handler so the subscription below does not have
    // to depend on it: a caller almost always passes an inline arrow, and
    // depending on it would resubscribe on every render. It is assigned in an
    // effect, not during render, so a render React throws away never publishes
    // a handler that did not go live.
    const handlerRef = useRef(handler);
    useEffect(() => {
      handlerRef.current = handler;
    });

    useEffect(() => {
      return bus.on(event, (payload: Events[K]) => handlerRef.current(payload));
    }, [bus, event]);
  }

  return { EventBusContext, useEventBus, useEvent };
}
