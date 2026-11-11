import { useCallback, useState } from "react";

import { useJsonRpc } from "@/hooks/useJsonRpc";
import { reconnectVideoSession } from "@/hooks/videoSession";
import notifications from "@/notifications";

// The bridge re-detects the source asynchronously after a replug: it drops HPD,
// reprograms its phy and only then produces a new frame. Restarting the WebRTC
// session sooner just captures the empty input, so wait before reconnecting.
const REPLUG_SETTLE_MS = 1500;

export interface HdmiReconnectState {
  reconnect: () => void;
  reconnecting: boolean;
}

// useHdmiReconnect triggers a driver-level HDMI replug on the device and then
// restarts the video session, which is the software equivalent of pulling the
// cable out and pushing it back in.
export function useHdmiReconnect(): HdmiReconnectState {
  const [send] = useJsonRpc();
  const [reconnecting, setReconnecting] = useState(false);

  const reconnect = useCallback(() => {
    if (reconnecting) return;
    setReconnecting(true);

    send("reconnectHdmi", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `HDMI reconnect failed: ${resp.error.data || resp.error.message}`,
        );
        setReconnecting(false);
        return;
      }

      window.setTimeout(async () => {
        await reconnectVideoSession();
        setReconnecting(false);
      }, REPLUG_SETTLE_MS);
    });
  }, [reconnecting, send]);

  return { reconnect, reconnecting };
}
