import { useCallback } from "react";

import { useJsonRpc } from "@/hooks/useJsonRpc";
import notifications from "@/notifications";

// Asks the device to wake the host over USB. The device signals a remote wakeup
// resume and then delivers a real keypress, because a resume signal alone does
// not bring every host back up.
export function useUsbWakeup() {
  const [send] = useJsonRpc();

  return useCallback(() => {
    send("sendUsbWakeupSignal", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to send USB wakeup signal: ${resp.error.data || "Unknown error"}`,
        );
      }
    });
  }, [send]);
}
