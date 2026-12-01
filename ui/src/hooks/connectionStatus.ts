import type { VideoState } from "@/hooks/stores";
import type { StatusTone } from "@/layout/core/bar_bottom/StatusPanel";
import { isUsbConfigured, isUsbUsable, usbStateLabel } from "@/hooks/usbState";

export const STATUS_COLORS: Record<StatusTone, string> = {
  ok: "rgba(0, 205, 27, 1)",
  warn: "rgba(250, 173, 20, 1)",
  bad: "rgba(255, 77, 79, 1)",
  idle: "rgba(205, 205, 205, 1)",
};

function status(label: string, tone: StatusTone) {
  return { label, tone, color: STATUS_COLORS[tone] };
}

export function hdmiStatus(state: VideoState["hdmiState"]) {
  switch (state) {
    case "ready": return status("Connected", "ok");
    case "connecting": return status("Connecting", "warn");
    // No signal and no lock are the normal state of a source that is simply not
    // driving the input, so they read as idle instead of as a fault. Only a source
    // that is present but unsupported (out of range) is worth a red warning.
    case "no_signal": return status("No Signal", "idle");
    case "no_lock": return status("No Lock", "idle");
    case "out_of_range": return status("Out of Range", "bad");
    default: return status("Unknown", "idle");
  }
}

export function usbStatus(state: string, emulationEnabled = true) {
  const normalized = state.trim().toLowerCase();
  if (!normalized || normalized === "unknown") return status("Unknown", "idle");
  if (!emulationEnabled) return status("Not started", "warn");
  const tone = isUsbConfigured(state) ? "ok" : isUsbUsable(state) ? "warn" : "idle";
  return status(usbStateLabel(state), tone);
}
