import { useCallback, useEffect, useState } from "react";
import { Button as AntdButton , Checkbox } from "antd";
import {useReactAt} from 'i18n-auto-extractor/react'
import { isMobile } from "react-device-detect";

import { ConfirmDialog } from "@components/ConfirmDialog";
import { SettingsPageHeader } from "@components/Settings/SettingsPageheader";
import { TextAreaWithLabel } from "@components/TextArea";
import { Button } from "@components/Button";
import { PasswordField } from "@components/PasswordField";
import { InputFieldWithLabel } from "@components/InputField";
import { useSettingsStore } from "@/hooks/stores";
import { useJsonRpc } from "@/hooks/useJsonRpc";
import { bumpDevModeRevision } from "@/hooks/useDeviceStatusSync";
import {
  clearDevUnlockTicket, currentDevUnlockTicket, DEV_MODE_UNLOCK_REQUIRED,
  storeDevUnlockTicket,
} from "@/utils/devModeUnlock";
import api from "@/api";
import { isOnDevice } from "@/main";
import notifications from "@/notifications";
import { SettingsItem } from "@components/Settings/SettingsView";

export default function SettingsAdvanced() {
  const { $at }= useReactAt();
  const [send] = useJsonRpc();

  const [sshKey, setSSHKey] = useState<string>("");
  const setDeveloperMode = useSettingsStore(state => state.setDeveloperMode);
  const [showLoopbackWarning, setShowLoopbackWarning] = useState(false);
  const [showRebootConfirm, setShowRebootConfirm] = useState(false);
  const [showConfigEdit, setShowConfigEdit] = useState(false);
  const [showConfigSavedReboot, setShowConfigSavedReboot] = useState(false);
  const [configContent, setConfigContent] = useState("");
  const [isSavingConfig, setIsSavingConfig] = useState(false);
  const [localLoopbackOnly, setLocalLoopbackOnly] = useState(false);
  const [apiKey, setApiKey] = useState<string>("");
  const [apiKeyInput, setApiKeyInput] = useState<string>("");
  const [mcpServerEnabled, setMcpServerEnabled] = useState(true);
  const [mcpListening, setMcpListening] = useState(false);
  const [devModeEnabled, setDevModeEnabled] = useState(false);
  const [showApiKeyClearWarning, setShowApiKeyClearWarning] = useState(false);
  const [devUnlockPending, setDevUnlockPending] = useState(false);
  const [unlockPassword, setUnlockPassword] = useState("");
  const [unlockCode, setUnlockCode] = useState("");
  const [unlockError, setUnlockError] = useState<string | null>(null);
  const [isUnlocking, setIsUnlocking] = useState(false);
  // Requirements come from the device, not from a route loader: this panel is
  // rendered inside the settings modal, which is not tied to one route.
  const [totpEnabled, setTotpEnabled] = useState(false);

  const settings = useSettingsStore();

  useEffect(() => {
    send("getSSHKeyState", {}, resp => {
      if ("error" in resp) return;
      setSSHKey(resp.result as string);
    });

    send("getLocalLoopbackOnly", {}, resp => {
      if ("error" in resp) return;
      setLocalLoopbackOnly(resp.result as boolean);
    });

    send("getApiKey", {}, resp => {
      if ("error" in resp) return;
      const key = resp.result as string;
      setApiKey(key);
      setApiKeyInput(key);
    });

    send("getDevModeState", {}, resp => {
      if ("error" in resp) return;
      const state = resp.result as {
        enabled: boolean;
        requiresUnlock?: boolean;
        totpEnabled?: boolean;
      };
      setDevModeEnabled(Boolean(state?.enabled));
      setTotpEnabled(Boolean(state?.totpEnabled));
      setDeveloperMode(Boolean(state?.enabled));
    });
  }, [send, setDeveloperMode]);

  // Once the switch is really on (for example, the ticket was still valid) the
  // credential panel has nothing left to ask for.
  useEffect(() => {
    if (devModeEnabled) setDevUnlockPending(false);
  }, [devModeEnabled]);

  const applyDevModeEnabled = useCallback(
    (unlockToken: string) => {
      send("setDevModeState", { enabled: true, unlockToken }, resp => {
        if ("error" in resp) {
          if (resp.error.code === DEV_MODE_UNLOCK_REQUIRED) {
            clearDevUnlockTicket();
            send("getDevModeState", {}, stateResp => {
              if ("error" in stateResp) {
                notifications.error(
                  `Failed to read developer mode state: ${stateResp.error.data || "Unknown error"}`,
                );
                return;
              }
              const state = stateResp.result as { totpEnabled?: boolean };
              setTotpEnabled(Boolean(state?.totpEnabled));
              setUnlockPassword("");
              setUnlockCode("");
              setUnlockError(null);
              setDevUnlockPending(true);
            });
            return;
          }
          notifications.error(
            `Failed to enable developer mode: ${resp.error.data || "Unknown error"}`,
          );
          return;
        }
        bumpDevModeRevision();
        setDevModeEnabled(true);
        setDeveloperMode(true);
        notifications.success(
          "Developer mode enabled: /debug/pprof and /metrics are now reachable",
        );
      });
    },
    [send, setDeveloperMode],
  );

  const handleDevModeToggle = useCallback(
    (enabled: boolean) => {
      if (!enabled) {
        // Turning it off is always allowed: it only takes capability away.
        send("setDevModeState", { enabled: false, unlockToken: "" }, resp => {
          if ("error" in resp) {
            notifications.error(
              `Failed to disable developer mode: ${resp.error.data || "Unknown error"}`,
            );
            return;
          }
          bumpDevModeRevision();
          setDevModeEnabled(false);
          setDeveloperMode(false);
          notifications.success(
            "Developer mode disabled: /debug/pprof and /metrics now return 404",
          );
        });
        return;
      }

      // A ticket minted a few minutes ago still counts, so flipping the switch
      // twice does not ask for the password twice.
      const ticket = currentDevUnlockTicket();
      if (ticket !== "") {
        applyDevModeEnabled(ticket);
        return;
      }

      // Ask the device what this unlock costs right now: the password may have
      // been added or removed since the panel was opened.
      send("getDevModeState", {}, resp => {
        if ("error" in resp) {
          notifications.error(
            `Failed to read developer mode state: ${resp.error.data || "Unknown error"}`,
          );
          return;
        }
        const state = resp.result as {
          requiresUnlock?: boolean;
          totpEnabled?: boolean;
        };
        const needsCredentials = Boolean(state?.requiresUnlock);
        setTotpEnabled(Boolean(state?.totpEnabled));

        if (!needsCredentials) {
          applyDevModeEnabled("");
          return;
        }

        setUnlockPassword("");
        setUnlockCode("");
        setUnlockError(null);
        setDevUnlockPending(true);
      });
    },
    [applyDevModeEnabled, send, setDeveloperMode],
  );

  const submitDevUnlock = useCallback(async () => {
    if (unlockPassword === "") {
      setUnlockError($at("Please enter your password"));
      return;
    }
    if (totpEnabled && unlockCode.trim() === "") {
      setUnlockError($at("Enter the code from your authenticator app"));
      return;
    }

    setIsUnlocking(true);
    setUnlockError(null);
    try {
      const res = await api.POST("/auth/dev/unlock", {
        password: unlockPassword,
        ...(totpEnabled ? { code: unlockCode.trim() } : {}),
      });
      const data = await res.json().catch(() => ({}) as { error?: string });
      if (!res.ok) {
        setUnlockError($at(data?.error || "Failed to verify"));
        return;
      }
      const ticket = String((data as { ticket?: string })?.ticket || "");
      storeDevUnlockTicket(ticket, (data as { expiresAt?: string })?.expiresAt);
      setDevUnlockPending(false);
      setUnlockPassword("");
      setUnlockCode("");
      applyDevModeEnabled(ticket);
    } catch (error) {
      console.error(error);
      setUnlockError($at("Failed to verify"));
    } finally {
      setIsUnlocking(false);
    }
  }, [
    $at,
    applyDevModeEnabled,
    totpEnabled,
    unlockCode,
    unlockPassword,
  ]);

  const cancelDevUnlock = useCallback(() => {
    setDevUnlockPending(false);
    setUnlockPassword("");
    setUnlockCode("");
    setUnlockError(null);
  }, []);

  const handleResetConfig = useCallback(() => {
    send("resetConfig", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to reset configuration: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      notifications.success("Configuration reset to default successfully");
    });
  }, [send]);

  const handleUpdateApiKey = useCallback(() => {
    if (apiKeyInput === "") {
      setShowApiKeyClearWarning(true);
      return;
    }
    send("setApiKey", { apiKey: apiKeyInput }, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to update API key: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      setApiKey(apiKeyInput);
      notifications.success("API key updated successfully");
    });
  }, [send, apiKeyInput]);

  // MCP server state lives in the management API, not in the JSON-RPC surface
  useEffect(() => {
    let cancelled = false;
    api
      .GET("/mcp/config")
      .then(res => (res.ok ? res.json() : null))
      .then(data => {
        if (!cancelled && data) {
          setMcpServerEnabled(Boolean(data.enabled));
          setMcpListening(Boolean(data.listening));
        }
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, []);

  const handleMcpServerToggle = useCallback((enabled: boolean) => {
    api
      .POST("/mcp/config", { enabled })
      .then(async res => {
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          notifications.error(
            `Failed to ${enabled ? "enable" : "disable"} MCP server: ${data?.error || "Unknown error"}`,
          );
          return;
        }
        setMcpServerEnabled(Boolean(data.enabled));
        setMcpListening(Boolean(data.listening));
        notifications.success(
          enabled ? "MCP server enabled" : "MCP server disabled",
        );
      })
      .catch(() =>
        notifications.error("Failed to update MCP server state"),
      );
  }, []);

  const handleGenerateApiKey = useCallback(() => {
    send("generateApiKey", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to generate API key: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      const newKey = resp.result as string;
      setApiKey(newKey);
      setApiKeyInput(newKey);
      notifications.success("New API key generated and saved");
    });
  }, [send]);

  const confirmClearApiKey = useCallback(() => {
    send("generateApiKey", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to generate API key: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      const newKey = resp.result as string;
      setApiKey(newKey);
      setApiKeyInput(newKey);
      notifications.success("New API key generated and saved");
    });
    setShowApiKeyClearWarning(false);
  }, [send]);

  const handleUpdateSSHKey = useCallback(() => {
    send("setSSHKeyState", { sshKey }, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to update SSH key: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      notifications.success("SSH key updated successfully");
    });
  }, [send, sshKey]);

  const applyLoopbackOnlyMode = useCallback(
    (enabled: boolean) => {
      send("setLocalLoopbackOnly", { enabled }, resp => {
        if ("error" in resp) {
          notifications.error(
            `Failed to ${enabled ? "enable" : "disable"} loopback-only mode: ${resp.error.data || "Unknown error"}`,
          );
          return;
        }
        setLocalLoopbackOnly(enabled);
        if (enabled) {
          notifications.success(
            "Loopback-only mode enabled. Restart your device to apply.",
          );
        } else {
          notifications.success(
            "Loopback-only mode disabled. Restart your device to apply.",
          );
        }
      });
    },
    [send, setLocalLoopbackOnly],
  );

  const handleLoopbackOnlyModeChange = useCallback(
    (enabled: boolean) => {
      // If trying to enable loopback-only mode, show warning first
      if (enabled) {
        setShowLoopbackWarning(true);
      } else {
        // If disabling, just proceed
        applyLoopbackOnlyMode(false);
      }
    },
    [applyLoopbackOnlyMode, setShowLoopbackWarning],
  );

  const confirmLoopbackModeEnable = useCallback(() => {
    applyLoopbackOnlyMode(true);
    setShowLoopbackWarning(false);
  }, [applyLoopbackOnlyMode, setShowLoopbackWarning]);

  const handleOpenConfigEditor = useCallback(() => {
    send("getConfigRaw", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to load configuration: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      setConfigContent(resp.result as string);
      setShowConfigEdit(true);
    });
  }, [send]);

  const handleSaveConfig = useCallback(() => {
    setIsSavingConfig(true);
    send("setConfigRaw", { configStr: configContent }, resp => {
      setIsSavingConfig(false);
      if ("error" in resp) {
        notifications.error(
          `Failed to save configuration: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      notifications.success("Configuration saved successfully");
      setShowConfigEdit(false);
      setShowConfigSavedReboot(true);
    });
  }, [send, configContent]);

  // Turning developer mode on swaps the whole settings page for the credential
  // form, the same shape the access page uses for password changes: the unlock
  // is a task, not a side note squeezed between two toggles.
  if (devUnlockPending) {
    return (
      <div className="flex w-full flex-col items-start justify-start space-y-4 text-left">
        <div>
          <h2 className="text-lg font-semibold dark:text-white">
            {$at("Enable Developer Mode")}
          </h2>
          <p className="text-sm text-slate-600 dark:text-[#ffffff]">
            {$at(
              "Enter your current password to enable developer mode. It opens a root shell on this device and the raw configuration editor.",
            )}
          </p>
        </div>
        <form
          className="w-full max-w-lg space-y-4"
          onSubmit={e => {
            e.preventDefault();
            if (!isUnlocking) void submitDevUnlock();
          }}
        >
          <PasswordField
            label={$at("Current Password")}
            placeholder={$at("Enter your current password")}
            value={unlockPassword}
            onChange={e => setUnlockPassword(e.target.value)}
            autoFocus
          />
          {totpEnabled && (
            <InputFieldWithLabel
              label={$at("Code or Recovery Code")}
              placeholder={$at("6-digit code, or a recovery code")}
              autoComplete="one-time-code"
              value={unlockCode}
              onChange={e => setUnlockCode(e.target.value)}
            />
          )}
          <div className="flex gap-x-2">
            <Button
              type="submit"
              size="SM"
              theme="primary"
              text={$at(isUnlocking ? "Verifying..." : "Enable Developer Mode")}
              disabled={isUnlocking}
            />
            <Button
              type="button"
              size="SM"
              theme="light"
              text={$at("Cancel")}
              onClick={cancelDevUnlock}
              disabled={isUnlocking}
            />
          </div>
          {unlockError && <p className="text-sm text-red-500">{unlockError}</p>}
        </form>
      </div>
    );
  }

  return (
    <div className="space-y-4">
      <SettingsPageHeader
        title={$at("Advanced")}
        description={$at("Access additional settings for troubleshooting and customization")}
      />

      <div className="space-y-4">
        <SettingsItem
          title={$at("Loopback-Only Mode")}
          description={$at("Restrict web interface access to localhost only (127.0.0.1)")}
        noCol
        >
          <Checkbox
            checked={localLoopbackOnly}
            onChange={e => handleLoopbackOnlyModeChange(e.target.checked)}
          />
        </SettingsItem>

        {isOnDevice && (
          <SettingsItem
            title={$at("Developer Mode")}
            description={$at(
              "Expose /debug/pprof and /metrics for troubleshooting. Turn this off when you are done.",
            )}
            noCol
          >
            <Checkbox
              checked={devModeEnabled}
              onChange={e => handleDevModeToggle(e.target.checked)}
            />
          </SettingsItem>
        )}

        {isOnDevice && (
          <div className="space-y-4">
            <SettingsItem
              title={$at("SSH Access")}
              description={$at("Add your SSH public key to enable secure remote access to the device")}
            />
            <div className="space-y-4">
              <TextAreaWithLabel
                label={$at("SSH Public Key")}
                value={sshKey || ""}
                rows={3}
                onChange={e => setSSHKey(e.target.value)}
                placeholder={$at("Enter your SSH public key")}
              />
              <p className="text-xs text-slate-600 dark:text-[#ffffff]">
                {$at("The default SSH user is ")} <strong>root</strong>.
              </p>
              <div className="flex items-center gap-x-2">
                <AntdButton
                  type="primary"
                  onClick={handleUpdateSSHKey}
                  className={isMobile?"w-full":""}
                >
                  {$at("Update SSH Key")}
                </AntdButton>
              </div>
            </div>
          </div>
        )}

        {isOnDevice && (
          <div className="space-y-4">
            <SettingsItem
              title={$at("Enable MCP server")}
              description={$at(
                mcpServerEnabled
                  ? mcpListening
                    ? "MCP server is listening on port 8081"
                    : "Enabled, but not listening on port 8081"
                  : "MCP server is disabled, port 8081 is closed",
              )}
              noCol
            >
              <Checkbox
                checked={mcpServerEnabled}
                onChange={e => handleMcpServerToggle(e.target.checked)}
              />
            </SettingsItem>
            {mcpServerEnabled && (
              <>
                <SettingsItem
                  title={$at("API Key")}
                  description={$at("MCP API key for authenticating MCP clients")}
                />
                <div className="space-y-4">
                  <TextAreaWithLabel
                    label={$at("API Key")}
                    value={apiKeyInput || ""}
                    rows={2}
                    onChange={e => setApiKeyInput(e.target.value)}
                    placeholder={$at("Enter API key or leave empty to auto-generate")}
                  />
                  <p className="text-xs text-slate-600 dark:text-[#ffffff]">
                    {$at(
                      "Used for authenticating MCP requests. The server cannot be enabled without a key.",
                    )}
                  </p>
                  <div className="flex items-center gap-x-2">
                    <AntdButton
                      type="primary"
                      onClick={handleUpdateApiKey}
                      className={isMobile?"w-full":""}
                    >
                      {$at("Save API Key")}
                    </AntdButton>
                    <AntdButton
                      onClick={handleGenerateApiKey}
                      className={isMobile?"w-full":""}
                    >
                      {$at("Generate New")}
                    </AntdButton>
                  </div>
                </div>
              </>
            )}
          </div>
        )}

        <SettingsItem
          title={$at("Force HTTP Transmission")}
          badge="Experimental"
          description={$at("Force using HTTP for video streaming instead of WebRTC")}
          noCol
        >
          <Checkbox
            checked={settings.forceHttp}
            onChange={e => {
              settings.setForceHttp(e.target.checked);
              window.location.reload();
            }}
          />
        </SettingsItem>

        <SettingsItem
          title={$at("Reboot System")}
          description={$at("Restart the device system")}
        >
          <AntdButton
            type="primary"
            className={`${isMobile?"w-full":""}`}
            onClick={() => {
              setShowRebootConfirm(true);
            }}
          >
            {$at("Reboot")}
          </AntdButton> 
        </SettingsItem>

        {/* Editing the raw config bypasses every validation the UI performs, and
            the reset button wipes the credentials too. Both stay hidden unless
            developer mode is on, which itself costs a password + 2FA check. */}
        {devModeEnabled && (
          <SettingsItem
            title={$at("Edit Configuration")}
            description={$at("Edit the raw configuration file directly")}
          >
            <AntdButton
              type="primary"
              className={`${isMobile?"w-full":""}`}
              onClick={handleOpenConfigEditor}
            >
              {$at("Edit")}
            </AntdButton>
          </SettingsItem>
        )}

        {devModeEnabled && (
          <SettingsItem
            title={$at("Reset Configuration")}
            description={$at("Reset configuration to default. This will log you out.Some configuration changes will take effect after restart system.")}
          >
            <AntdButton
              type="primary"
              className={`${isMobile?"w-full":""}`}
              onClick={() => {
                handleResetConfig();
                window.location.reload();
              }}
            >
              {$at("Reset Config")}
            </AntdButton>
          </SettingsItem>
        )}
      </div>

      <ConfirmDialog
        open={showLoopbackWarning}
        onClose={() => {
          setShowLoopbackWarning(false);
        }}
        title="Enable Loopback-Only Mode?"
        description={
          <>
            <p>
              WARNING: This will restrict web interface access to localhost (127.0.0.1)
              only.
            </p>
            <p>Before enabling this feature, make sure you have either:</p>
            <ul className="list-disc space-y-1 pl-5 text-xs text-slate-700 dark:text-slate-300">
              <li>SSH access configured and tested</li>
              <li>Cloud access enabled and working</li>
            </ul>
          </>
        }
        variant="warning"
        confirmText="I Understand, Enable Anyway"
        onConfirm={confirmLoopbackModeEnable}
      />

      <ConfirmDialog
        open={showApiKeyClearWarning}
        onClose={() => {
          setShowApiKeyClearWarning(false);
        }}
        title={$at("Clear API Key?")}
        description={
          <>
            <p>
              {$at("Setting the API key to empty will auto-generate a new random key.")}
            </p>
            <p className="text-xs text-slate-600 dark:text-slate-400 mt-2">
              {$at("Make sure to update your clients with the new key after saving.")}
            </p>
          </>
        }
        variant="warning"
        cancelText={$at("Cancel")}
        confirmText={$at("Generate New Key")}
        onConfirm={confirmClearApiKey}
      />

      <ConfirmDialog
        open={showRebootConfirm}
        onClose={() => {
          setShowRebootConfirm(false);
        }}
        title={$at("Reboot System?")}
        description={
          <>
            <p>
              {$at("Are you sure you want to reboot the system?")}
            </p>
            <p className="text-xs text-slate-600 dark:text-slate-400 mt-2">
              {$at("The device will restart and you will be disconnected from the web interface.")}
            </p>
          </>
        }
        variant="danger"
        cancelText={$at("Cancel")}
        confirmText={$at("Reboot")}
        onConfirm={() => {
          setShowRebootConfirm(false);
          send("reboot", { force: false }, resp => {
            if ("error" in resp) {
              notifications.error(
                `Failed to reboot: ${resp.error.data || "Unknown error"}`,
              );
              return;
            }
            notifications.success("System rebooting...");
          });
        }}
      />

      <ConfirmDialog
        open={showConfigEdit}
        onClose={() => setShowConfigEdit(false)}
        title={$at("Edit Configuration")}
        description={
          <div className="space-y-4">
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {$at("Edit the raw configuration JSON. Be careful when making changes as invalid JSON can cause system issues.")}
            </p>
            <textarea
              value={configContent}
              onChange={e => setConfigContent(e.target.value)}
              className="w-full h-64 p-3 font-mono text-sm bg-gray-50 dark:bg-gray-800 border border-gray-300 dark:border-gray-600 rounded-md focus:ring-2 focus:ring-blue-500 focus:border-transparent dark:text-white"
              spellCheck={false}
            />
          </div>
        }
        variant="info"
        cancelText={$at("Cancel")}
        confirmText={isSavingConfig ? `${$at("Saving")}...` : $at("Save")}
        onConfirm={handleSaveConfig}
        isConfirming={isSavingConfig}
      />

      <ConfirmDialog
        open={showConfigSavedReboot}
        onClose={() => setShowConfigSavedReboot(false)}
        title={$at("Configuration Saved")}
        description={
          <>
            <p>
              {$at("Configuration has been saved successfully. Some changes may require a system restart to take effect.")}
            </p>
            <p className="text-xs text-slate-600 dark:text-slate-400 mt-2">
              {$at("Would you like to restart the system now?")}
            </p>
          </>
        }
        variant="info"
        cancelText={$at("Later")}
        confirmText={$at("Restart Now")}
        onConfirm={() => {
          setShowConfigSavedReboot(false);
          send("reboot", { force: false }, resp => {
            if ("error" in resp) {
              notifications.error(
                `Failed to reboot: ${resp.error.data || "Unknown error"}`,
              );
              return;
            }
            notifications.success("System rebooting...");
          });
        }}
      />
    </div>
  );
}
