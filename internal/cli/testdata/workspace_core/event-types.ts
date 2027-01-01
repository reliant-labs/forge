// An app merges its own events into @/lib/events. Each app in the workspace
// declares "editor:focusNode" with the payload type it likes (NodeID, written
// by the test), and neither sees the other's.
import { getEventBus } from "@/lib/events";
import { useEvent } from "@/lib/use-event";

declare module "@/lib/events" {
  interface EventMap {
    "editor:focusNode": { nodeId: NodeID };
  }
}

export function useTypedEvents(good: NodeID, bad: OtherNodeID) {
  const bus = getEventBus();
  bus.emit("editor:focusNode", { nodeId: good });
  bus.emit("auth:expired");
  bus.emit("toast:show", { message: "ok" });
  // @ts-expect-error the other app's payload type
  bus.emit("editor:focusNode", { nodeId: bad });
  // @ts-expect-error not an event
  bus.emit("editor:nothing");
  // @ts-expect-error an event with a payload needs it
  bus.emit("toast:show");
  useEvent("editor:focusNode", ({ nodeId }) => {
    const id: NodeID = nodeId;
    // @ts-expect-error not the other app's type
    const other: OtherNodeID = nodeId;
    void [id, other];
  });
}
