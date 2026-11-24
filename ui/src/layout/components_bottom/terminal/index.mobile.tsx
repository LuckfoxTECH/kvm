import React, { useCallback, useState } from "react";
import { Alert, Button } from "antd";
import { useReactAt } from "i18n-auto-extractor/react";

import { useRTCStore, useSerialStore, useSettingsStore } from "@/hooks/stores";
import TerminalKVM from "@/layout/components_bottom/terminal/TerminalKVM";
import TerminalSerial from "@/layout/components_bottom/terminal/TerminalSerial";
import { dark_bd_style, dark_bg_style_fun } from "@/layout/theme_color";
import { useTheme } from "@/layout/contexts/ThemeContext";

type TabType = "kvm" | "serial";

const MobileTerminal: React.FC = () => {
  const { $at }= useReactAt(); 
  const [activeTab, setActiveTab] = useState<TabType>("kvm");
  const {isDark}=useTheme();
  const kvmTerminal = useRTCStore(state => state.kvmTerminal);
  const serialConsole = useRTCStore(state => state.serialConsole);
  // The KVM terminal is a root shell on this device; the device only opens the
  // channel with developer mode on, so the tab stays closed until then.
  const developerMode = useSettingsStore(state => state.developerMode);
  const isKVMLocked = !developerMode;

  // Indicator light: green only when the serial channel is up AND the backend
  // port is really open (the port state is owned by the server).
  const serialConnected = useSerialStore(state => state.isConnected);
  const serialChannelOpen = serialConsole?.readyState === "open";
  const isSerialLive = serialConsole !== null && serialChannelOpen && serialConnected;
  const serialDotClass = [
    "inline-block w-2.5 h-2.5 rounded-full shrink-0",
    isSerialLive
      ? "bg-emerald-500 shadow-[0_0_8px_2px_rgba(16,185,129,0.7)]"
      : "bg-gray-400 ring-1 ring-gray-500/50",
  ].join(" ");
  const serialDotTitle = isSerialLive
    ? $at("Serial port connected")
    : $at("Serial port disconnected");

  const renderContent = useCallback(() => {
    switch (activeTab) {
      case "kvm":
        if (isKVMLocked) {
          return (
            <div className="flex flex-col items-center justify-center h-full p-4">
              <Alert
                message={$at("Developer mode is required")}
                description={$at(
                  "The KVM terminal runs a shell on this device. Turn on Developer Mode in Settings > Advanced to use it.",
                )}
                type="warning"
                showIcon
              />
            </div>
          );
        }
        if (kvmTerminal == null) {
          return (
            <div className="flex flex-col items-center justify-center h-full p-4">
              <Alert
                message={$at("KVM channel is not open")}
                description={$at(
                  "The device opens the KVM channel only while Developer Mode is on. Turn on Developer Mode in Settings > Advanced, or check that the device connection is alive, then reopen the terminal.",
                )}
                type="warning"
                showIcon
              />
            </div>
          );
        }
        return (
          <TerminalKVM
            type="kvm"
            dataChannel={kvmTerminal}
          />
        );
      case "serial":
        if (serialConsole == null) {
          return (
            <div className="flex flex-col items-center justify-center h-full p-4">
              <Alert
                message={$at("Serial channel is not open")}
                description={$at(
                  "The device did not open the serial channel. Check that the device connection is alive, then reopen the terminal.",
                )}
                type="warning"
                showIcon
              />
            </div>
          );
        }
        return (
          <TerminalSerial
            type="serial"
            dataChannel={serialConsole}
          />
        );
    }
  },[kvmTerminal, serialConsole,activeTab,isKVMLocked,$at]);

  return (
    <div className="h-full w-full flex flex-col bg-transparent justify-between items-start">
      <div className="h-[calc(100%-50px)] w-full">
        {renderContent()}
      </div>

      <div className={`${dark_bg_style_fun(isDark)} w-screen h-[50px] flex flex-row justify-center items-center border-t ${dark_bd_style}`}>
        <Button
          type={activeTab === "kvm" ? "primary" : "default"}
          size="large"
          className="w-[48%] h-9 text-base font-medium !rounded-l-lg !rounded-r-none"
          onClick={() => setActiveTab("kvm")}
        >
          {$at("KVM Terminal")}
        </Button>

        <Button
          type={activeTab === "serial" ? "primary" : "default"}
          size="large"
          className="w-[48%] h-9 text-base font-medium !rounded-l-none !rounded-r-lg"
          onClick={() => setActiveTab("serial")}
        >
          <span className="inline-flex items-center gap-1">
            <span title={serialDotTitle} className={serialDotClass} />
            {$at("Serial Console")}
          </span>
        </Button>
      </div>
    </div>
  );
};

export default MobileTerminal;