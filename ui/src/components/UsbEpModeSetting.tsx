import { useReactAt } from "i18n-auto-extractor/react";

import { SettingsItem } from "@components/Settings/SettingsView";

import { useUsbEpModeData } from "../layout/components_bottom/usbepmode/useUsbEpModeData";

import { SelectMenuBasic } from "./SelectMenuBasic";
import Fieldset from "./Fieldset";

export type { UsbDeviceConfig } from "../layout/components_bottom/usbepmode/usbModeOptions";

export function UsbEpModeSetting() {
  const { $at } = useReactAt();
  const {
    usbEpMode,
    loading,
    usbDeviceConfig,
    audioMode,
    onUsbEpModeChange,
    onUsbConfigChange,
    onAudioModeChange,
  } = useUsbEpModeData();

  const handleUsbEpModeChange = (e: React.ChangeEvent<HTMLSelectElement>) => {
    if (loading) return;
    const mode = e.target.value;
    onUsbEpModeChange(mode);
    onUsbConfigChange({
      ...usbDeviceConfig,
      audio: mode === "uac",
      mtp: mode === "mtp",
    });
    onAudioModeChange(mode === "uac" ? "usb" : "disabled", false);
  };

  return (
    <Fieldset disabled={loading} className="space-y-4">
      <div className="h-px w-full bg-slate-800/10 dark:bg-slate-300/20" />
      <SettingsItem
        loading={loading}
        title={$at("USB Expansion Function")}
        description={$at("Select the active USB function (MTP or UAC)")}
      >
        <SelectMenuBasic
          size="SM"
          label=""
          value={usbEpMode}
          fullWidth
          onChange={handleUsbEpModeChange}
          options={[
            { value: "uac", label: $at("UAC(USB Audio Card)") },
            { value: "mtp", label: $at("MTP(Media Transfer Protocol)") },
            { value: "disabled", label: $at("Disabled") },
          ]}
        />
      </SettingsItem>

      {usbEpMode === "uac" && (
        <SettingsItem
          loading={loading}
          title="Audio Mode"
          badge="Experimental"
          description="Set the working mode of the audio"
        >
          <SelectMenuBasic
            size="SM"
            label=""
            value={audioMode}
            options={[
              { value: "disabled", label: $at("Disabled") },
              { value: "usb", label: $at("USB") },
              //{ value: "hdmi", label: "HDMI"},
            ]}
            onChange={e => onAudioModeChange(e.target.value)}
          />
        </SettingsItem>
      )}
    </Fieldset>
  );
}
