import React from "react";

import { cx } from "@/cva.config";
import UsbSVG from "@/assets/second/usb.svg?react";
import StatusCard from "@components/Header/StatusCards";
import { HidState, useHidStore } from "@/hooks/stores";
import { usbStatus } from "@/hooks/connectionStatus";

type USBStates = HidState["usbState"];

export default function USBStateStatus({
  state,
}: {
  state: USBStates;
  peerConnectionState?: RTCPeerConnectionState | null;
}) {
  const emulationEnabled = useHidStore(store => store.usbEmulationEnabled);
  const status = usbStatus(state, emulationEnabled);
  return (
    <StatusCard
      title="USB"
      status={status.label}
      statusColor={status.color}
      icon={({ className }) => <UsbSVG className={cx(className)} />}
      iconClassName="h-5 w-5 shrink-0"
      statusIndicatorClassName="border"
    />
  );
}
