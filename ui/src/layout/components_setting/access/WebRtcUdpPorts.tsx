import { useEffect, useState } from "react";
import { useReactAt } from "i18n-auto-extractor/react";

import { useJsonRpc } from "@/hooks/useJsonRpc";
import notifications from "@/notifications";
import { Button } from "@components/Button";
import { ConfirmDialog } from "@components/ConfirmDialog";
import { InputField } from "@components/InputField";
import { SettingsItem } from "@components/Settings/SettingsView";

// An empty field and "0" both mean "no fixed range".
function parsePortField(raw: string): number | null {
  const trimmed = raw.trim();
  if (!trimmed) return 0;
  if (!/^\d+$/.test(trimmed)) return null;
  const value = Number(trimmed);
  return value <= 65535 ? value : null;
}

export default function WebRtcUdpPorts() {
  const { $at } = useReactAt();
  const [send] = useJsonRpc();

  const [portMin, setPortMin] = useState("");
  const [portMax, setPortMax] = useState("");
  const [showRestartConfirm, setShowRestartConfirm] = useState(false);

  useEffect(() => {
    send("getRtcServersConfig", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `${$at("Failed to load the UDP port range")}: ${resp.error.data || $at("Unknown error")}`,
        );
        return;
      }

      const cfg = resp.result as { udpPortMin?: number; udpPortMax?: number };
      setPortMin(cfg.udpPortMin ? String(cfg.udpPortMin) : "");
      setPortMax(cfg.udpPortMax ? String(cfg.udpPortMax) : "");
    });
  }, [send]);

  // Validate locally so the user gets an immediate explanation; the backend
  // rejects the same combinations again before anything is written to disk.
  const requestSave = () => {
    const min = parsePortField(portMin);
    const max = parsePortField(portMax);

    if (min === null || max === null) {
      notifications.error($at("Each port must be a number between 0 and 65535"));
      return;
    }
    if ((min === 0) !== (max === 0)) {
      notifications.error($at("Set both ports, or leave both empty for dynamic ports"));
      return;
    }
    if (min !== 0 && min > max) {
      notifications.error($at("The first port must not be greater than the second"));
      return;
    }

    setShowRestartConfirm(true);
  };

  const save = () => {
    const min = parsePortField(portMin) ?? 0;
    const max = parsePortField(portMax) ?? 0;

    send("setWebRTCUDPPorts", { params: { min, max } }, resp => {
      if ("error" in resp) {
        notifications.error(
          `${$at("Failed to save the UDP port range")}: ${resp.error.data || $at("Unknown error")}`,
        );
        return;
      }

      setPortMin(min ? String(min) : "");
      setPortMax(max ? String(max) : "");
      notifications.success($at("UDP port range saved. Changes take effect after a restart."));
    });
  };

  return (
    <>
      <SettingsItem
        title={$at("UDP Port Range")}
        description={$at(
          "Fixed UDP ports for the WebRTC media transport. Valid range is 0 to 65535. Leave both empty or both 0 to use dynamic ports. Requires a restart.",
        )}
      >
        <div className="flex shrink-0 items-center gap-x-2">
          <InputField
            value={portMin}
            onChange={e => setPortMin(e.target.value)}
            placeholder="0"
            inputMode="numeric"
            aria-label={$at("Minimum UDP port")}
            className="min-w-0 !w-[110px]"
          />
          <span className="text-sm text-slate-500 dark:text-slate-400">–</span>
          <InputField
            value={portMax}
            onChange={e => setPortMax(e.target.value)}
            placeholder="65535"
            inputMode="numeric"
            aria-label={$at("Maximum UDP port")}
            className="min-w-0 !w-[110px]"
          />
          <Button size="MD" theme="primary" text={$at("Save")} onClick={requestSave} />
        </div>
      </SettingsItem>

      <ConfirmDialog
        open={showRestartConfirm}
        onClose={() => setShowRestartConfirm(false)}
        title={$at("Save UDP Port Range?")}
        description={$at(
          "The new UDP port range is applied the next time the WebRTC transport starts. Restart the device for it to take effect.",
        )}
        variant="warning"
        confirmText={$at("Save")}
        cancelText={$at("Cancel")}
        onConfirm={() => {
          setShowRestartConfirm(false);
          save();
        }}
      />
    </>
  );
}
