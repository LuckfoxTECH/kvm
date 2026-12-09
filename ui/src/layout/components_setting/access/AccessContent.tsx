import { useLoaderData } from "react-router-dom";
import { useCallback, useEffect, useRef, useState } from "react";
import { Button as AntdButton, Select ,Checkbox} from "antd";
import {useReactAt} from 'i18n-auto-extractor/react'
import { isMobile } from "react-device-detect";

import api from "@/api";
import { SettingsPageHeader } from "@components/Settings/SettingsPageheader";
import { GridCard } from "@components/Card";
import { Button } from "@components/Button";
import { InputFieldWithLabel } from "@components/InputField";
import { SettingsSectionHeader } from "@components/Settings/SettingsSectionHeader";
import { useDeviceUiNavigation } from "@/hooks/useAppNavigation";
import notifications from "@/notifications";
import { DEVICE_API } from "@/ui.config";
import { useJsonRpc } from "@/hooks/useJsonRpc";
import { isOnDevice } from "@/main";
import { TextAreaWithLabel } from "@components/TextArea";
import { ConfigTemplateField } from "./ConfigTemplateField";
import tailscaleLogo from "@assets/logos/tailscale.png";
import zerotierLogo from "@assets/logos/zerotier.png";
import netbirdLogo from "@assets/logos/netbird.png";
import wireguardLogo from "@assets/logos/wireguard.png";
import easytierLogo from "@assets/logos/easytier.png";
import vntLogo from "@assets/logos/vnt.png";
import frpLogo from "@assets/logos/frp.png";
import npsLogo from "@assets/logos/nps.png";
import cloudflareLogo from "@assets/logos/cloudflare.png";
import {
  EASYTIER_TOML_TEMPLATE,
  FRPC_TOML_TEMPLATE,
  VNT2_TOML_TEMPLATE,
  VNT_INI_TEMPLATE,
  WIREGUARD_CONF_TEMPLATE,
} from "./configTemplates";
import { LocalDevice } from "@/layout/index.pc";
import { SettingsItem } from "@components/Settings/SettingsView";
import { useVpnStore, useLocalAuthModalStore, useSettingsStore } from "@/hooks/stores";
import { LogDialog } from "@components/LogDialog";
import { Dialog } from "@/layout/components_setting/access/auth";
import AutoHeight from "@components/AutoHeight";
import FirewallSettings from "./FirewallSettings";
import WebRtcServersSettings from "./WebRtcServers";
import WebRtcUdpPorts from "./WebRtcUdpPorts";
import LoadingSpinner from "@components/LoadingSpinner";

export interface TailScaleResponse {
  state: string;
  loginUrl: string;
  ip: string;
  xEdge: boolean;
}

export interface ZeroTierResponse {
  state: string;
  networkID: string;
  ip: string;
}

export interface FrpcResponse {
  running: boolean;
}

export interface NpcResponse {
  running: boolean;
}

export interface EasyTierRunningResponse {
  running: boolean;
}

export interface EasyTierResponse {
  config_mode: string;
  name: string;
  secret: string;
  node: string;
  config_file: string;
}

export interface VntRunningResponse {
  running: boolean;
}

export interface VntResponse {
  config_mode: string;
  token: string;
  device_id: string;
  name: string;
  server_addr: string;
  config_file: string;
  model?: string;
  password?: string;
}

export interface Vnt2Response {
  config_mode: string; // "params" | "file" | "sub"
  network_code: string;
  device_id: string;
  name: string;
  server_addr: string;
  config_file: string;
  sub_link: string;
  password?: string;
  ctrl_port?: number | null;
}

export interface CloudflaredRunningResponse {
  running: boolean;
}

export interface NetbirdStatusResponse {
  running: boolean;
  connected: boolean;
  state: string; // down, disconnected, starting, needs_auth, connected_no_port, connected, unknown
  ip: string;
  fqdn: string;
  ssoLoginUrl: string;
  version: string;
  managementUrl: string;
  unknownReason?: string;
  statusOutput?: string;
}

// netbirdio's hosted management service. The daemon expects the gRPC port to be
// spelled out, so Cloud mode always sends this exact value.
const NETBIRD_CLOUD_MANAGEMENT_URL = "https://api.netbird.io:443";

// Cloud pins the URL above; selfhosted reveals the input field so the user can
// point the client at their own management server.
type NetbirdServerMode = "cloud" | "selfhosted";

export interface VpnAutoStartStatusResponse {
  tool: string;
  status: string;
  attempts: number;
  maxRetries: number;
  lastError: string;
}
type ManagedVpnTool = "frpc" | "npc" | "easytier" | "vnt" | "vnt2" | "cloudflared" | "netbird";

export interface VpnToolSystemInfo {
  goos: string;
  goarch: string;
  uname_arch: string;
  arch_label: string;
  arch_keywords: string[];
}

export interface VpnToolStatus {
  tool: string;
  installed: boolean;
  source: string;
  current_version: string;
  detected_version: string;
  managed_versions: string[];
}

export interface VpnToolReleaseAsset {
  name: string;
  url: string;
  arch_match: boolean;
}

export interface VpnToolRelease {
  tag_name: string;
  assets: VpnToolReleaseAsset[];
}

export interface VpnToolInstallTask {
  tool: string;
  running: boolean;
  progress: number;
  message: string;
  logs: string[];
  error: string;
  version: string;
  updated_at: number;
}

export interface WireguardStatus {
  running: boolean;
}

export interface WireguardConfig {
  network_name: string;
  config_file: string;
}



export interface TLSState {
  mode: "self-signed" | "custom" | "disabled";
  certificate?: string;
  privateKey?: string;
}

const loader = async () => {
  if (isOnDevice) {
    const status = await api
      .GET(`${DEVICE_API}/device`)
      .then(res => res.json() as Promise<LocalDevice>);
    return status;
  }
  return null;
};

export default function SettingsAccessIndex() {
  const [openDialog, setOpenDialog] = useState(false);
  const hasRecoveryCodes = useLocalAuthModalStore(state => state.recoveryCodes.length > 0);
  
  if (openDialog || hasRecoveryCodes) {
    return <Dialog onClose={() => setOpenDialog(false)} />;
  }

  return <AccessContent setOpenDialog={setOpenDialog} />;
}

function AccessContent({ setOpenDialog }: { setOpenDialog: (open: boolean) => void }) {
  const { $at }= useReactAt();
  const loaderData = useLoaderData() as LocalDevice | null;
  const { setModalView } = useLocalAuthModalStore();
  const settings = useSettingsStore();
  const [send] = useJsonRpc();

  const [dataLoaded, setDataLoaded] = useState(false);
  const [deviceId, setDeviceId] = useState<string | null>(null);

  const [tlsMode, setTlsMode] = useState<string>("disabled");
  const [tlsCert, setTlsCert] = useState<string>("");
  const [tlsKey, setTlsKey] = useState<string>("");

  const [activeTab, setActiveTab] = useState("tailscale");
  const [vpnAutoStartStatusMap, setVpnAutoStartStatusMap] = useState<Record<string, VpnAutoStartStatusResponse>>({});
  const vpnAutoStartLogRef = useRef<Record<string, string>>({});
    
  const tailScaleConnectionState = useVpnStore(state => state.tailScaleConnectionState);
  const tailScaleLoginUrl = useVpnStore(state => state.tailScaleLoginUrl);
  const tailScaleXEdge = useVpnStore(state => state.tailScaleXEdge)
  const tailScaleIP = useVpnStore(state => state.tailScaleIP);
  const setTailScaleConnectionState = useVpnStore(state => state.setTailScaleConnectionState);
  const setTailScaleLoginUrl = useVpnStore(state => state.setTailScaleLoginUrl); 
  const setTailScaleXEdge = useVpnStore(state => state.setTailScaleXEdge);
  const setTailScaleIP = useVpnStore(state => state.setTailScaleIP);
  const [tailScaleStatusLoading, setTailScaleStatusLoading] = useState(false);
  const [tailScaleActionLoading, setTailScaleActionLoading] = useState(false);
  
  const zeroTierConnectionState = useVpnStore(state => state.zeroTierConnectionState);
  const zeroTierNetworkID = useVpnStore(state => state.zeroTierNetworkID);
  const zeroTierIP = useVpnStore(state => state.zeroTierIP);
  const setZeroTierConnectionState = useVpnStore(state => state.setZeroTierConnectionState);
  const setZeroTierNetworkID = useVpnStore(state => state.setZeroTierNetworkID);
  const setZeroTierIP = useVpnStore(state => state.setZeroTierIP);

  const [tempNetworkID, setTempNetworkID] = useState("");
  const [isDisconnecting, setIsDisconnecting] = useState(false);
 
  const [frpcToml, setFrpcToml] = useState<string>("");
  const [frpcLog, setFrpcLog] = useState<string>("");
  const [showFrpcLogModal, setShowFrpcLogModal] = useState(false);
  const [frpcRunningStatus, setFrpcRunningStatus] = useState<FrpcResponse>({ running: false });
  
  const [npcArgs, setNpcArgs] = useState<string>("");
  const [npcLog, setNpcLog] = useState<string>("");
  const [showNpcLogModal, setShowNpcLogModal] = useState(false);
  const [npcRunningStatus, setNpcRunningStatus] = useState<NpcResponse>({ running: false });

  const [tempEasyTierNetworkName, setTempEasyTierNetworkName] = useState("");
  const [tempEasyTierNetworkSecret, setTempEasyTierNetworkSecret] = useState("");
  const [tempEasyTierNetworkNodeMode, setTempEasyTierNetworkNodeMode] = useState("default");
  const [tempEasyTierNetworkNode, setTempEasyTierNetworkNode] = useState("tcp://public.easytier.cn:11010");
  const [tempEasyTierConfigMode, setTempEasyTierConfigMode] = useState("params"); // "params" | "file"
  const [easyTierConfigFileContent, setEasyTierConfigFileContent] = useState("");
  const [easyTierRunningStatus, setEasyTierRunningStatus] = useState<EasyTierRunningResponse>({ running: false });
  const [showEasyTierLogModal, setShowEasyTierLogModal] = useState(false);
  const [showEasyTierNodeInfoModal, setShowEasyTierNodeInfoModal] = useState(false);
  const [easyTierLog, setEasyTierLog] = useState<string>("");
  const [easyTierNodeInfo, setEasyTierNodeInfo] = useState<string>("");
  const [easyTierConfig, setEasyTierConfig] = useState<EasyTierResponse>({
    config_mode: "params",
    name: "",
    secret: "",
    node: "",
    config_file: "",
  });
  
  const [wireguardConfigFileContent, setWireguardConfigFileContent] = useState<string>("");
  const [wireguardLog, setWireguardLog] = useState<string>("");
  const [showWireguardLogModal, setShowWireguardLogModal] = useState(false);
  const [wireguardInfo, setWireguardInfo] = useState<string>("");
  const [showWireguardInfoModal, setShowWireguardInfoModal] = useState(false);
  const [wireguardRunningStatus, setWireguardRunningStatus] = useState<WireguardStatus>({ running: false });

  const [vntConfigMode, setVntConfigMode] = useState("params"); // "params" or "file"
  const [tempVntToken, setTempVntToken] = useState("");
  const [tempVntDeviceId, setTempVntDeviceId] = useState("");
  const [tempVntName, setTempVntName] = useState("");
  const [tempVntServerAddr, setTempVntServerAddr] = useState("");
  const [vntConfigFileContent, setVntConfigFileContent] = useState("");
  const [vntRunningStatus, setVntRunningStatus] = useState<VntRunningResponse>({ running: false });
  const [showVntLogModal, setShowVntLogModal] = useState(false);
  const [showVntInfoModal, setShowVntInfoModal] = useState(false);
  const [vntLog, setVntLog] = useState<string>("");
  const [vntInfo, setVntInfo] = useState<string>("");
  const [vntConfig, setVntConfig] = useState<VntResponse>({
    config_mode: "params",
    token: "",
    device_id: "",
    name: "",
    server_addr: "",
    config_file: "",
    model: "",
    password: "",
  });
  const [tempVntModel, setTempVntModel] = useState("aes_gcm");
  const [tempVntPassword, setTempVntPassword] = useState("");

  // Vnt2 (VNT 2.x) is a separate tool from vnt (v1): its own config, log and RPC.
  const [vnt2ConfigMode, setVnt2ConfigMode] = useState("params"); // "params" | "file" | "sub"
  const [tempVnt2NetworkCode, setTempVnt2NetworkCode] = useState("");
  const [tempVnt2DeviceId, setTempVnt2DeviceId] = useState("");
  const [tempVnt2Name, setTempVnt2Name] = useState("");
  const [tempVnt2ServerAddr, setTempVnt2ServerAddr] = useState("");
  const [tempVnt2SubLink, setTempVnt2SubLink] = useState("");
  const [tempVnt2Password, setTempVnt2Password] = useState("");
  const [vnt2CtrlPort, setVnt2CtrlPort] = useState("29871");
  const [vnt2ConfigFileContent, setVnt2ConfigFileContent] = useState("");
  const [vnt2RunningStatus, setVnt2RunningStatus] = useState<VntRunningResponse>({ running: false });
  const [showVnt2LogModal, setShowVnt2LogModal] = useState(false);
  const [showVnt2InfoModal, setShowVnt2InfoModal] = useState(false);
  const [vnt2Log, setVnt2Log] = useState<string>("");
  const [vnt2Info, setVnt2Info] = useState<string>("");
  const [vnt2Config, setVnt2Config] = useState<Vnt2Response>({
    config_mode: "params",
    network_code: "",
    device_id: "",
    name: "",
    server_addr: "",
    config_file: "",
    sub_link: "",
    password: "",
    ctrl_port: null,
  });

  // Cloudflare Tunnel
  const [cloudflaredRunningStatus, setCloudflaredRunningStatus] = useState<CloudflaredRunningResponse>({ running: false });
  const [cloudflaredToken, setCloudflaredToken] = useState("");
  const [cloudflaredLog, setCloudflaredLog] = useState<string>("");
  const [showCloudflaredLogModal, setShowCloudflaredLogModal] = useState(false);

	// Netbird
	const [netbirdStatus, setNetbirdStatus] = useState<NetbirdStatusResponse>({ running: false, connected: false, state: "down", ip: "", fqdn: "", ssoLoginUrl: "", version: "", managementUrl: "" });
	const [netbirdManagementUrl, setNetbirdManagementUrl] = useState("");
	const [netbirdServerMode, setNetbirdServerMode] = useState<NetbirdServerMode>("cloud");
	const [showNetbirdStatusModal, setShowNetbirdStatusModal] = useState(false);
	const [netbirdStatusText, setNetbirdStatusText] = useState<string>("");
	const [netbirdPolling, setNetbirdPolling] = useState(false);
	const [netbirdStatusLoading, setNetbirdStatusLoading] = useState(true);
	const [netbirdStarting, setNetbirdStarting] = useState(false);
	const [netbirdActionLoading, setNetbirdActionLoading] = useState(false);
	const [netbirdAutoStartPending, setNetbirdAutoStartPending] = useState(false);
	const netbirdManagementUrlRef = useRef("");
	const netbirdAutoStartDeadlineRef = useRef(0);
	const netbirdAutoStartSuppressedRef = useRef(false);
	const netbirdBusy = netbirdStatusLoading || netbirdPolling || netbirdStarting || netbirdActionLoading || netbirdAutoStartPending;
  const activeVpnAutoStartStatus = activeTab === "tailscale" ? vpnAutoStartStatusMap.tailscale : undefined;

  const [vpnToolSystemInfo, setVpnToolSystemInfo] = useState<VpnToolSystemInfo | null>(null);
  const [vpnToolStatusMap, setVpnToolStatusMap] = useState<Record<string, VpnToolStatus>>({});
  // Tools whose status query is in flight. Devices answer it by probing the tool
  // binary, so the first response can take a while and must not read as "absent".
  const [vpnToolStatusLoadingMap, setVpnToolStatusLoadingMap] = useState<
    Record<string, boolean>
  >({});
  const [vpnToolReleasesMap, setVpnToolReleasesMap] = useState<Record<string, VpnToolRelease[]>>({});
  const [vpnToolSelectedVersionMap, setVpnToolSelectedVersionMap] = useState<Record<string, string>>({});
  const [vpnToolSelectedAssetMap, setVpnToolSelectedAssetMap] = useState<Record<string, string>>({});
  const [vpnToolBusyMap, setVpnToolBusyMap] = useState<Record<string, boolean>>({});
  const [vpnToolInstallTaskMap, setVpnToolInstallTaskMap] = useState<Record<string, VpnToolInstallTask>>({});
  const [vpnToolInstallPanelOpenMap, setVpnToolInstallPanelOpenMap] = useState<Record<string, boolean>>({
    frpc: false,
    npc: false,
    easytier: false,
    vnt: false,
		vnt2: false,
		cloudflared: false,
		netbird: false,
	});


  // Function to update TLS state - accepts a mode parameter
  const updateTlsState = useCallback(
    (mode: string, cert?: string, key?: string) => {
      const state = { mode } as TLSState;
      if (cert && key) {
        state.certificate = cert;
        state.privateKey = key;
      }

      send("setTLSState", { state }, resp => {
        if ("error" in resp) {
          notifications.error(
            `Failed to update TLS settings: ${resp.error.data || "Unknown error"}`,
          );
          return;
        }

        notifications.success("TLS settings updated successfully");
      });
    },
    [send],
  );

  const getCloudflaredStatus = useCallback(() => {
    send("getCloudflaredStatus", {}, resp => {
      if ("error" in resp) {
        notifications.error(`Failed to get Cloudflare status: ${resp.error.data || "Unknown error"}`);
        return;
      }
      setCloudflaredRunningStatus(resp.result as CloudflaredRunningResponse);
    });
  }, [send]);

  const handleStartCloudflared = useCallback(() => {
    if (!cloudflaredToken) {
      notifications.error("Please enter Cloudflare Tunnel Token");
      return;
    }
    send("startCloudflared", { token: cloudflaredToken }, resp => {
      if ("error" in resp) {
        notifications.error(`Failed to start Cloudflare: ${resp.error.data || "Unknown error"}`);
        setCloudflaredRunningStatus({ running: false });
        return;
      }
      notifications.success("Cloudflare started");
      setCloudflaredRunningStatus({ running: true });
    });
  }, [send, cloudflaredToken]);

  const handleStopCloudflared = useCallback(() => {
    send("stopCloudflared", {}, resp => {
      if ("error" in resp) {
        notifications.error(`Failed to stop Cloudflare: ${resp.error.data || "Unknown error"}`);
        return;
      }
      notifications.success("Cloudflare stopped");
      setCloudflaredRunningStatus({ running: false });
    });
  }, [send]);

  const handleGetCloudflaredLog = useCallback(() => {
    send("getCloudflaredLog", {}, resp => {
      if ("error" in resp) {
        notifications.error(`Failed to get Cloudflare log: ${resp.error.data || "Unknown error"}`);
        setCloudflaredLog("");
        return;
      }
      setCloudflaredLog(resp.result as string);
      setShowCloudflaredLogModal(true);
    });
  }, [send]);

	// Netbird callbacks
	const handleCopyNetbirdLink = useCallback(async (text: string) => {
		try {
			if (navigator.clipboard?.writeText && window.isSecureContext) {
				await navigator.clipboard.writeText(text);
			} else {
				const textArea = document.createElement("textarea");
				textArea.value = text;
				textArea.style.position = "fixed";
				textArea.style.opacity = "0";
				document.body.appendChild(textArea);
				textArea.focus();
				textArea.select();
				document.execCommand("copy");
				document.body.removeChild(textArea);
			}
			notifications.success($at("Copied"), { duration: 4000 });
		} catch {
			notifications.error("Failed to copy link");
		}
	}, [$at]);

	const getNetbirdStatus = useCallback((silent = false) => {
		if (!silent) {
			setNetbirdStatusLoading(true);
		}
		send("getNetbirdStatus", {}, resp => {
			if ("error" in resp) {
				setNetbirdActionLoading(false);
				if (!silent) {
					setNetbirdStatusLoading(false);
					notifications.error(`Failed to get Netbird status: ${resp.error.data || "Unknown error"}`);
				}
				return;
			}
			const result = resp.result as NetbirdStatusResponse;
			if (result.state === "unknown") {
				console.warn("Netbird status resolved to unknown", {
					state: result.state,
					unknownReason: result.unknownReason || "",
					statusOutput: result.statusOutput || "",
					managementUrl: result.managementUrl || "",
				});
			}
			setNetbirdStatus(result);
			const savedManagementUrl = result.managementUrl || netbirdManagementUrlRef.current;
			const netbirdStartupActive =
				result.running ||
				result.state === "starting" ||
				netbirdStarting ||
				netbirdPolling ||
				netbirdAutoStartDeadlineRef.current > 0;
			const shouldTrackAutoStart =
				Boolean(savedManagementUrl) &&
				!netbirdAutoStartSuppressedRef.current &&
				netbirdStartupActive;
			const reachedStableAutoStartState =
				result.connected ||
				result.state === "down" ||
				result.state === "needs_auth" ||
				result.state === "connected" ||
				result.state === "connected_no_port";

			if (!shouldTrackAutoStart) {
				netbirdAutoStartDeadlineRef.current = 0;
				setNetbirdAutoStartPending(false);
			} else {
				if (netbirdAutoStartDeadlineRef.current === 0) {
					netbirdAutoStartDeadlineRef.current = Date.now() + 45000;
				}

				if (reachedStableAutoStartState) {
					netbirdAutoStartDeadlineRef.current = 0;
					setNetbirdAutoStartPending(false);
				} else if (Date.now() < netbirdAutoStartDeadlineRef.current) {
					setNetbirdAutoStartPending(true);
				} else {
					netbirdAutoStartDeadlineRef.current = 0;
					setNetbirdAutoStartPending(false);
				}
			}
			if (!silent) {
				setNetbirdStatusLoading(false);
			}
			setNetbirdActionLoading(false);
			// The saved URL decides which mode the panel opens in: Cloud is the default,
			// anything else is a self-hosted server the user typed in earlier.
			if (result.managementUrl) {
				const savedUrl = result.managementUrl.trim();
				if (savedUrl === NETBIRD_CLOUD_MANAGEMENT_URL) {
					setNetbirdServerMode("cloud");
				} else {
					setNetbirdServerMode("selfhosted");
					if (!netbirdManagementUrlRef.current) {
						setNetbirdManagementUrl(savedUrl);
					}
				}
			}
		});
	}, [send, netbirdPolling, netbirdStarting]);

	useEffect(() => {
		netbirdManagementUrlRef.current = netbirdManagementUrl;
	}, [netbirdManagementUrl]);

	const handleStartNetbird = useCallback(() => {
		netbirdAutoStartSuppressedRef.current = false;
		netbirdAutoStartDeadlineRef.current = 0;
		setNetbirdAutoStartPending(false);
		setNetbirdStarting(true);
		send("startNetbird", {}, resp => {
			if ("error" in resp) {
				setNetbirdStarting(false);
				notifications.error(`Failed to start Netbird: ${resp.error.data || "Unknown error"}`);
				return;
			}
			notifications.success("Netbird service started");
			getNetbirdStatus();
		});
	}, [send, getNetbirdStatus]);

	const handleStopNetbird = useCallback(() => {
		netbirdAutoStartSuppressedRef.current = true;
		netbirdAutoStartDeadlineRef.current = 0;
		setNetbirdAutoStartPending(false);
		setNetbirdActionLoading(true);
		send("stopNetbird", {}, resp => {
			if ("error" in resp) {
				setNetbirdActionLoading(false);
				notifications.error(`Failed to stop Netbird: ${resp.error.data || "Unknown error"}`);
				return;
			}
			notifications.success("Netbird service stopped");
			setNetbirdStatus(prev => ({ ...prev, running: false, connected: false, state: "down", ip: "", fqdn: "", ssoLoginUrl: "" }));
			setNetbirdPolling(false);
			getNetbirdStatus();
		});
	}, [getNetbirdStatus, send]);

	const handleNetbirdUp = useCallback(() => {
		// Cloud mode ignores the input field, self-hosted mode needs it filled in.
		const managementUrl =
			netbirdServerMode === "cloud" ? NETBIRD_CLOUD_MANAGEMENT_URL : netbirdManagementUrl.trim();
		if (!managementUrl) {
			notifications.error("Please enter management URL");
			return;
		}
		netbirdAutoStartSuppressedRef.current = false;
		netbirdAutoStartDeadlineRef.current = 0;
		setNetbirdAutoStartPending(false);
		setNetbirdStatus(prev => ({ ...prev, running: true, connected: false, state: "disconnected", ip: "", fqdn: "", ssoLoginUrl: "" }));
		setNetbirdPolling(true);
		send("netbirdUp", { managementUrl }, resp => {
			if ("error" in resp) {
				notifications.error(`Failed to connect Netbird: ${resp.error.data || "Unknown error"}`);
				setNetbirdPolling(false);
				return;
			}
			// netbirdUp is now non-blocking, start polling for SSO URL
		});
	}, [send, netbirdManagementUrl, netbirdServerMode]);

	const handleNetbirdDown = useCallback(() => {
		netbirdAutoStartSuppressedRef.current = true;
		netbirdAutoStartDeadlineRef.current = 0;
		setNetbirdAutoStartPending(false);
		setNetbirdActionLoading(true);
		send("netbirdDown", {}, resp => {
			if ("error" in resp) {
				setNetbirdActionLoading(false);
				notifications.error(`Failed to disconnect Netbird: ${resp.error.data || "Unknown error"}`);
				return;
			}
			notifications.success("Netbird disconnected");
			setNetbirdStatus(prev => ({ ...prev, connected: false, state: "disconnected", ip: "", fqdn: "", ssoLoginUrl: "" }));
			setNetbirdPolling(false);
			getNetbirdStatus();
		});
	}, [getNetbirdStatus, send]);

	const handleGetNetbirdStatusText = useCallback(() => {
		send("getNetbirdStatusText", {}, resp => {
			if ("error" in resp) {
				notifications.error(`Failed to get Netbird status: ${resp.error.data || "Unknown error"}`);
				return;
			}
			setNetbirdStatusText(resp.result as string);
			setShowNetbirdStatusModal(true);
		});
	}, [send]);

	useEffect(() => {
		if (activeTab !== "netbird") return;
		getNetbirdStatus();
		const timer = setInterval(() => {
			getNetbirdStatus(true);
		}, 5000);
		return () => {
			clearInterval(timer);
		};
	}, [activeTab, getNetbirdStatus]);

	useEffect(() => {
		if (activeTab !== "netbird" || !netbirdAutoStartPending) return;
		const timer = setInterval(() => {
			getNetbirdStatus(true);
		}, 2000);
		return () => {
			clearInterval(timer);
		};
	}, [activeTab, getNetbirdStatus, netbirdAutoStartPending]);

	useEffect(() => {
		if (netbirdStarting && netbirdStatus.running) {
			setNetbirdStarting(false);
		}
	}, [netbirdStarting, netbirdStatus.running]);

	useEffect(() => {
		if (!netbirdPolling) return;
		const timer = setInterval(() => {
			send("getNetbirdUpLog", {}, resp => {
				if ("error" in resp) return;
				const result = resp.result as NetbirdStatusResponse;
				if (result.state === "unknown") {
					console.warn("Netbird up polling resolved to unknown", {
						state: result.state,
						unknownReason: result.unknownReason || "",
						statusOutput: result.statusOutput || "",
						managementUrl: result.managementUrl || "",
					});
				}
				if (result.ssoLoginUrl) {
					setNetbirdStatus(prev => ({
						...prev,
						running: result.running,
						connected: false,
						state: "needs_auth",
						ssoLoginUrl: result.ssoLoginUrl,
						ip: "",
						fqdn: "",
					}));
					setNetbirdPolling(false); // SSO URL found, stop polling
					return;
				}
				if (result.connected) {
					console.log("Netbird connected");
					setNetbirdStatus(prev => ({
						...prev,
						running: result.running,
						connected: true,
						state: result.state || "connected",
						ssoLoginUrl: "",
						ip: result.ip,
						fqdn: result.fqdn,
					}));
					setNetbirdPolling(false);
				}
			});
		}, 2000);
		const timeout = setTimeout(() => {
			setNetbirdPolling(false);
			getNetbirdStatus();
			notifications.error("Netbird connection timeout, please check your network or try again");
		}, 60000);
		return () => {
			clearInterval(timer);
			clearTimeout(timeout);
		};
	}, [getNetbirdStatus, netbirdPolling, send]);

	// Cloud / self-hosted switch for the management server. Cloud pins the official
	// endpoint; self-hosted reveals the URL input that used to be always visible.
	const renderNetbirdManagementServer = (editable: boolean) => {
		const modes: { key: NetbirdServerMode; label: string }[] = [
			{ key: "cloud", label: $at("Cloud") },
			{ key: "selfhosted", label: $at("Self-hosted") },
		];
		return (
			<div className="space-y-2">
				<SettingsItem
					title={$at("Management Server")}
					description={$at("Connect to NetBird Cloud or your own self-hosted management server.")}
				>
					<div className="inline-flex shrink-0 rounded-lg bg-slate-100 p-1 dark:bg-slate-800">
						{modes.map(mode => {
							const selected = netbirdServerMode === mode.key;
							return (
								<button
									key={mode.key}
									type="button"
									disabled={!editable}
									onClick={() => setNetbirdServerMode(mode.key)}
									className={`rounded-md px-3 py-1 text-xs font-medium transition-colors ${
										selected
											? "bg-[rgba(22,152,217,1)] text-white dark:bg-[rgba(45,106,229,1)]"
											: "text-slate-600 dark:text-slate-400"
									} ${editable ? "" : "cursor-not-allowed opacity-60"}`}
								>
									{mode.label}
								</button>
							);
						})}
					</div>
				</SettingsItem>
				{netbirdServerMode === "selfhosted" && (
					<InputFieldWithLabel
						size="SM"
						label={$at("Management URL")}
						value={netbirdManagementUrl}
						onChange={e => setNetbirdManagementUrl(e.target.value)}
						disabled={!editable}
						placeholder={$at("Enter management URL")}
					/>
				)}
			</div>
		);
	};

	const managedTools: ManagedVpnTool[] = ["frpc", "npc", "easytier", "vnt", "vnt2", "cloudflared", "netbird"];

  const getVpnToolSystemInfo = useCallback(() => {
    send("getVpnToolSystemInfo", {}, resp => {
      if ("error" in resp) {
        notifications.error(`Failed to get system architecture info: ${resp.error.data || "Unknown error"}`);
        return;
      }
      setVpnToolSystemInfo(resp.result as VpnToolSystemInfo);
    });
  }, [send]);

  const getVpnToolStatus = useCallback((tool: ManagedVpnTool) => {
    setVpnToolStatusLoadingMap(prev => ({ ...prev, [tool]: true }));
    send("getVpnToolStatus", { tool }, resp => {
      setVpnToolStatusLoadingMap(prev => ({ ...prev, [tool]: false }));
      if ("error" in resp) {
        notifications.error(`Failed to get ${tool} status: ${resp.error.data || "Unknown error"}`);
        return;
      }
      setVpnToolStatusMap(prev => ({ ...prev, [tool]: resp.result as VpnToolStatus }));
    });
  }, [send]);

  const listVpnToolReleases = useCallback((tool: ManagedVpnTool) => {
    send("listVpnToolReleases", { tool }, resp => {
      if ("error" in resp) {
        notifications.error(`Failed to list ${tool} releases: ${resp.error.data || "Unknown error"}`);
        return;
      }
      const releases = resp.result as VpnToolRelease[];
      setVpnToolReleasesMap(prev => ({ ...prev, [tool]: releases }));
      if (!releases.length) {
        return;
      }
      setVpnToolSelectedVersionMap(prev => {
        if (prev[tool]) return prev;
        return { ...prev, [tool]: releases[0].tag_name };
      });
      setVpnToolSelectedAssetMap(prev => {
        if (prev[tool]) return prev;
        const firstRelease = releases[0];
        const preferred = firstRelease.assets.find(asset => asset.arch_match) || firstRelease.assets[0];
        return preferred ? { ...prev, [tool]: preferred.url } : prev;
      });
    });
  }, [send]);

  const refreshVpnToolManager = useCallback((tool: ManagedVpnTool, withReleases: boolean) => {
    getVpnToolStatus(tool);
    if (withReleases) {
      listVpnToolReleases(tool);
    }
  }, [getVpnToolStatus, listVpnToolReleases]);

  const getVpnToolInstallTask = useCallback((tool: ManagedVpnTool) => {
    send("getVpnToolInstallTask", { tool }, resp => {
      if ("error" in resp) {
        return;
      }
      setVpnToolInstallTaskMap(prev => ({ ...prev, [tool]: resp.result as VpnToolInstallTask }));
    });
  }, [send]);

  const handleVpnToolVersionChange = useCallback((tool: ManagedVpnTool, version: string) => {
    setVpnToolSelectedVersionMap(prev => ({ ...prev, [tool]: version }));
    const releases = vpnToolReleasesMap[tool] || [];
    const selectedRelease = releases.find(release => release.tag_name === version);
    if (!selectedRelease || !selectedRelease.assets.length) {
      setVpnToolSelectedAssetMap(prev => ({ ...prev, [tool]: "" }));
      return;
    }
    const preferred = selectedRelease.assets.find(asset => asset.arch_match) || selectedRelease.assets[0];
    setVpnToolSelectedAssetMap(prev => ({ ...prev, [tool]: preferred?.url || "" }));
  }, [vpnToolReleasesMap]);

  const handleInstallVpnTool = useCallback((tool: ManagedVpnTool) => {
    const version = vpnToolSelectedVersionMap[tool];
    const downloadURL = vpnToolSelectedAssetMap[tool];
    const releases = vpnToolReleasesMap[tool] || [];
    const release = releases.find(item => item.tag_name === version);
    const selectedAsset = release?.assets.find(asset => asset.url === downloadURL);
    if (!version || !downloadURL || !selectedAsset) {
      notifications.error(`Please select version and release asset for ${tool}`);
      return;
    }
    setVpnToolBusyMap(prev => ({ ...prev, [tool]: true }));
    send("startVpnToolInstall", { tool, version, assetName: selectedAsset.name, downloadURL }, resp => {
      setVpnToolBusyMap(prev => ({ ...prev, [tool]: false }));
      if ("error" in resp) {
        notifications.error(`Failed to install ${tool}: ${resp.error.data || "Unknown error"}`);
        return;
      }
      notifications.success(`${tool} install task started (${version})`);
      getVpnToolInstallTask(tool);
    });
  }, [send, vpnToolSelectedVersionMap, vpnToolSelectedAssetMap, vpnToolReleasesMap, getVpnToolInstallTask]);

  const handleUninstallVpnToolVersion = useCallback((tool: ManagedVpnTool, version: string) => {
    if (!version) {
      notifications.error("Please select installed version");
      return;
    }
    setVpnToolBusyMap(prev => ({ ...prev, [tool]: true }));
    send("uninstallVpnToolVersion", { tool, version }, resp => {
      setVpnToolBusyMap(prev => ({ ...prev, [tool]: false }));
      if ("error" in resp) {
        notifications.error(`Failed to uninstall ${tool} version ${version}: ${resp.error.data || "Unknown error"}`);
        return;
      }
      notifications.success(`${tool} ${version} uninstalled`);
      refreshVpnToolManager(tool, true);
    });
  }, [send, refreshVpnToolManager]);

  // Opening this panel used to probe every managed tool: one `--version` fork per
  // tool, which spiked CPU to 100% and starved the audio pipeline. Only the
  // active tab is probed now; the rest of the snapshot is cheap (memory + stat).
  useEffect(() => {
    managedTools.forEach(tool => {
      getVpnToolInstallTask(tool);
    });
  }, [getVpnToolInstallTask]);

  // Poll install tasks only while one is actually running. Polling every tool
  // each second re-rendered this whole panel and pinned the CPU.
  const runningVpnToolInstalls = managedTools.filter(tool => vpnToolInstallTaskMap[tool]?.running);
  const runningVpnToolInstallKey = runningVpnToolInstalls.join(",");
  useEffect(() => {
    if (!runningVpnToolInstallKey) return;
    const tools = runningVpnToolInstallKey.split(",") as ManagedVpnTool[];
    const timer = setInterval(() => {
      tools.forEach(tool => getVpnToolInstallTask(tool));
    }, 1000);
    return () => clearInterval(timer);
  }, [runningVpnToolInstallKey, getVpnToolInstallTask]);

  useEffect(() => {
    const tabToolMap: Partial<Record<string, ManagedVpnTool>> = {
      frp: "frpc",
      nps: "npc",
      easytier: "easytier",
      vnt: "vnt",
      vnt2: "vnt2",
      cloudflared: "cloudflared",
      netbird: "netbird",
    };
    const tool = tabToolMap[activeTab];
    if (tool) {
      getVpnToolSystemInfo();
      refreshVpnToolManager(tool, false);
    }
    if (activeTab === "cloudflared") {
      getCloudflaredStatus();
    }
  }, [activeTab, refreshVpnToolManager, getCloudflaredStatus, getVpnToolSystemInfo]);

  // Handle TLS mode change
  const handleTlsModeChange = (value: string) => {
    setTlsMode(value);

    // For "disabled" and "self-signed" modes, immediately apply the settings
    if (value !== "custom") {
      updateTlsState(value);
    }
  };

  const handleTlsCertChange = (value: string) => {
    setTlsCert(value);
  };

  const handleTlsKeyChange = (value: string) => {
    setTlsKey(value);
  };

  // Update the custom TLS settings button click handler
  const handleCustomTlsUpdate = () => {
    updateTlsState(tlsMode, tlsCert, tlsKey);
  };

  // Fetch device ID and cloud state on component mount
  useEffect(() => {
    let pending = 2;
    const checkDone = () => {
      pending--;
      if (pending <= 0) setDataLoaded(true);
    };

    send("getTLSState", {}, resp => {
      if ("error" in resp) {
        console.error(resp.error);
      } else {
        const tlsState = resp.result as TLSState;
        setTlsMode(tlsState.mode);
        if (tlsState.certificate) setTlsCert(tlsState.certificate);
        if (tlsState.privateKey) setTlsKey(tlsState.privateKey);
      }
      checkDone();
    });

    send("getDeviceID", {}, resp => {
      if ("error" in resp) {
        console.error(resp.error);
      } else {
        setDeviceId(resp.result as string);
      }
      checkDone();
    });
  }, [send]);

  const getVpnAutoStartStatus = useCallback(() => {
    send("getVpnAutoStartStatus", {}, resp => {
      if ("error" in resp) return;
      setVpnAutoStartStatusMap((resp.result as Record<string, VpnAutoStartStatusResponse>) || {});
    });
  }, [send]);

  useEffect(() => {
    getVpnAutoStartStatus();
    const timer = setInterval(() => {
      getVpnAutoStartStatus();
    }, 5000);
    return () => {
      clearInterval(timer);
    };
  }, [getVpnAutoStartStatus]);

  useEffect(() => {
    Object.values(vpnAutoStartStatusMap).forEach(status => {
      if (status.status !== "retrying" && status.status !== "failed") return;
      const logKey = `${status.status}:${status.attempts}:${status.lastError}`;
      if (vpnAutoStartLogRef.current[status.tool] === logKey) return;
      vpnAutoStartLogRef.current[status.tool] = logKey;
      console.error("VPN auto start failed", {
        tool: status.tool,
        status: status.status,
        attempts: status.attempts,
        maxRetries: status.maxRetries,
        lastError: status.lastError,
      });
    });
  }, [vpnAutoStartStatusMap]);

  const normalizeTailScaleState = useCallback((state?: string) => {
    if (["closed", "connecting", "connected", "disconnected", "logined"].includes(state || "")) {
      return state as "closed" | "connecting" | "connected" | "disconnected" | "logined";
    }
    return "disconnected";
  }, []);

  const applyTailScaleResult = useCallback((result: TailScaleResponse) => {
    setTailScaleConnectionState(normalizeTailScaleState(result.state));
    setTailScaleLoginUrl(result.loginUrl || "");
    setTailScaleIP(result.ip || "");
    if (typeof result.xEdge === "boolean") {
      setTailScaleXEdge(result.xEdge);
    }
  }, [normalizeTailScaleState, setTailScaleConnectionState, setTailScaleIP, setTailScaleLoginUrl, setTailScaleXEdge]);

  const getTailScaleStatus = useCallback((silent = false) => {
    if (!silent) {
      setTailScaleStatusLoading(true);
    }
    send("getTailScaleSettings", {}, resp => {
      if ("error" in resp) {
        setTailScaleActionLoading(false);
        if (!silent) {
          setTailScaleStatusLoading(false);
          notifications.error(`Failed to get TailScale status: ${resp.error.data || "Unknown error"}`);
        }
        return;
      }
      applyTailScaleResult(resp.result as TailScaleResponse);
      setTailScaleActionLoading(false);
      if (!silent) {
        setTailScaleStatusLoading(false);
      }
    });
  }, [applyTailScaleResult, send]);

  const tailScaleBusy = tailScaleStatusLoading || tailScaleActionLoading || tailScaleConnectionState === "connecting";

  const handleTailScaleLogin = useCallback(() => {
    setTailScaleConnectionState("connecting");
    setTailScaleActionLoading(true);

    send("loginTailScale", { xEdge: tailScaleXEdge }, resp => {
      if ("error" in resp) {
        setTailScaleActionLoading(false);
        notifications.error(
          `Failed to login TailScale: ${resp.error.data || "Unknown error"}`,
        );
        setTailScaleConnectionState("closed");
        setTailScaleLoginUrl("");
        setTailScaleIP("");
        return;
      }
      applyTailScaleResult(resp.result as TailScaleResponse);
      setTailScaleActionLoading(false);
    });
  }, [applyTailScaleResult, send, tailScaleXEdge]);

  const handleTailScaleXEdgeChange = (enabled: boolean) => {
    setTailScaleXEdge(enabled);
  };

  const handleTailScaleLogout = useCallback(() => { 
    setIsDisconnecting(true);
    setTailScaleActionLoading(true);
    send("logoutTailScale", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to logout TailScale: ${resp.error.data || "Unknown error"}`,
        );  
        setIsDisconnecting(false);
        setTailScaleActionLoading(false);
        return;
      }
      setTailScaleConnectionState("disconnected"); 
      setTailScaleLoginUrl("");
      setTailScaleIP("");  
      setIsDisconnecting(false);
      getTailScaleStatus();
    });
  },[getTailScaleStatus, send, setTailScaleConnectionState, setTailScaleIP, setTailScaleLoginUrl]);

  const handleTailScaleCancel = useCallback(() => { 
    setIsDisconnecting(true);
    setTailScaleActionLoading(true);
    send("cancelTailScale", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to cancel TailScale: ${resp.error.data || "Unknown error"}`,
        );  
        setIsDisconnecting(false);
        setTailScaleActionLoading(false);
        return;
      }
      setTailScaleConnectionState("disconnected"); 
      setTailScaleLoginUrl("");
      setTailScaleIP("");  
      setIsDisconnecting(false);
      getTailScaleStatus();
    });
  },[getTailScaleStatus, send, setTailScaleConnectionState, setTailScaleIP, setTailScaleLoginUrl]);

  useEffect(() => {
    if (activeTab !== "tailscale") return;
    getTailScaleStatus();
    const timer = setInterval(() => {
      getTailScaleStatus(true);
    }, 3000);
    return () => {
      clearInterval(timer);
    };
  }, [activeTab, getTailScaleStatus]);

  const handleZeroTierLogin = useCallback(() => {  
    setZeroTierConnectionState("connecting");
    const currentNetworkID = tempNetworkID;
    
    if (!/^[0-9a-f]{16}$/.test(currentNetworkID)) {
      notifications.error("Please enter a valid Network ID");
    setZeroTierConnectionState("disconnected");
      return;      
    }
    setZeroTierNetworkID(currentNetworkID);
    send("loginZeroTier", { networkID: currentNetworkID }, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to login ZeroTier: ${resp.error.data || "Unknown error"}`,
        );

        setZeroTierConnectionState("closed"); 
        setZeroTierNetworkID("");
        setZeroTierIP("");
        return;
      }

      const result = resp.result as ZeroTierResponse;
      const validState = ["closed", "connecting", "connected", "disconnected" , "logined" ].includes(result.state)
      ? result.state as "closed" | "connecting" | "connected" | "disconnected" | "logined"
      : "closed";
      setZeroTierConnectionState(validState);
      setZeroTierIP(result.ip);
    });
  }, [send, tempNetworkID]);
  
  const handleZeroTierNetworkIdChange = useCallback((e: React.ChangeEvent<HTMLInputElement>) => {
    const value = e.target.value.trim();
    setTempNetworkID(value);
  }, []);

  const handleZeroTierLogout = useCallback(() => {  
    send("logoutZeroTier", { networkID: zeroTierNetworkID }, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to logout ZeroTier: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      setZeroTierConnectionState("disconnected");
      setZeroTierNetworkID("");
      setZeroTierIP("");
    });
  },[send, zeroTierNetworkID]);

  const handleStartFrpc = useCallback(() => {
    send("startFrpc", { frpcToml }, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to start frpc: ${resp.error.data || "Unknown error"}`,
        );
        setFrpcRunningStatus({ running: false });
        return;
      }
      notifications.success("frpc started");
      setFrpcRunningStatus({ running: true });
    });
  }, [send, frpcToml]);
  
  const handleStopFrpc = useCallback(() => {
    send("stopFrpc", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to stop frpc: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      notifications.success("frpc stopped");
      setFrpcRunningStatus({ running: false });
    });
  }, [send]);

  const handleGetFrpcLog = useCallback(() => {
    send("getFrpcLog", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get frpc log: ${resp.error.data || "Unknown error"}`,
        );
        setFrpcLog("");
        return;
      }
      setFrpcLog(resp.result as string);
      setShowFrpcLogModal(true);
    });
  }, [send]);

  const getFrpcToml = useCallback(() => {
    send("getFrpcToml", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get frpc toml: ${resp.error.data || "Unknown error"}`,
        );
        setFrpcToml("");
        return;
      }
      setFrpcToml(resp.result as string);
    });
  }, [send]);
  
  const getFrpcStatus = useCallback(() => {
    send("getFrpcStatus", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get frpc status: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      setFrpcRunningStatus(resp.result as FrpcResponse);
    });
  }, [send]);

  useEffect(() => {
    getFrpcStatus();
    getFrpcToml();
  }, [getFrpcStatus, getFrpcToml]);

  const handleStartNpc = useCallback(() => {
    send("startNpc", { npcArgs }, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to start npc: ${resp.error.data || "Unknown error"}`,
        );
        setNpcRunningStatus({ running: false });
        return;
      }
      notifications.success("npc started");
      setNpcRunningStatus({ running: true });
    });
  }, [send, npcArgs]);

  const handleStopNpc = useCallback(() => {
    send("stopNpc", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to stop npc: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      notifications.success("npc stopped");
      setNpcRunningStatus({ running: false });
    });
  }, [send]);

  const handleGetNpcLog = useCallback(() => {
    send("getNpcLog", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get npc log: ${resp.error.data || "Unknown error"}`,
        );
        setNpcLog("");
        return;
      }
      setNpcLog(resp.result as string);
      setShowNpcLogModal(true);
    });
  }, [send]);

  const getNpcArgs = useCallback(() => {
    send("getNpcArgs", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get npc arguments: ${resp.error.data || "Unknown error"}`,
        );
        setNpcArgs("");
        return;
      }
      setNpcArgs(resp.result as string);
    });
  }, [send]);

  const getNpcStatus = useCallback(() => {
    send("getNpcStatus", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get npc status: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      setNpcRunningStatus(resp.result as NpcResponse);
    });
  }, [send]);

  useEffect(() => {
    getNpcStatus();
    getNpcArgs();
  }, [getNpcStatus, getNpcArgs]);

  const handleStartEasyTier = useCallback(() => {
    if (tempEasyTierConfigMode === "file") {
      if (!easyTierConfigFileContent.trim()) {
        notifications.error("Please enter the EasyTier configuration file content");
        return;
      }
    } else if (!tempEasyTierNetworkName.trim()) {
      // Only the network name is mandatory in params mode, easytier picks the
      // rest (dhcp address, secret-less network, no explicit peer) itself.
      notifications.error("Please enter EasyTier network name");
      return;
    }

    const payload = {
      config_mode: tempEasyTierConfigMode,
      name: tempEasyTierConfigMode === "params" ? tempEasyTierNetworkName : "",
      secret: tempEasyTierConfigMode === "params" ? tempEasyTierNetworkSecret : "",
      node: tempEasyTierConfigMode === "params" ? tempEasyTierNetworkNode : "",
      config_file: tempEasyTierConfigMode === "file" ? easyTierConfigFileContent : "",
    };

    setEasyTierConfig(payload);
    send("startEasyTier", payload, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to start EasyTier: ${resp.error.data || "Unknown error"}`,
        );
        setEasyTierRunningStatus({ running: false });
        return;
      }
      notifications.success("EasyTier started");
      setEasyTierRunningStatus({ running: true });
    });
  }, [
    send,
    tempEasyTierConfigMode,
    tempEasyTierNetworkName,
    tempEasyTierNetworkSecret,
    tempEasyTierNetworkNode,
    easyTierConfigFileContent,
  ]);

  const handleStopEasyTier = useCallback(() => {
    send("stopEasyTier", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to stop EasyTier: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      notifications.success("EasyTier stopped");
      setEasyTierRunningStatus({ running: false });
    });
  }, [send]);

  const handleGetEasyTierLog = useCallback(() => {
    send("getEasyTierLog", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get EasyTier log: ${resp.error.data || "Unknown error"}`,
        );
        setEasyTierLog("");
        return;
      }
      setEasyTierLog(resp.result as string);
      setShowEasyTierLogModal(true);
    });
  }, [send]);
  
  const handleGetEasyTierNodeInfo = useCallback(() => {
    send("getEasyTierNodeInfo", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get EasyTier Node Info: ${resp.error.data || "Unknown error"}`,
        );
        setEasyTierNodeInfo("");
        return;
      }
      setEasyTierNodeInfo(resp.result as string);
      setShowEasyTierNodeInfoModal(true);
    });
  }, [send]);

  const getEasyTierConfig = useCallback(() => {
    send("getEasyTierConfig", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get EasyTier config: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      const result = resp.result as EasyTierResponse;
      setEasyTierConfig({
        config_mode: result.config_mode || "params",
        name: result.name || "",
        secret: result.secret || "",
        node: result.node || "",
        config_file: result.config_file || "",
      });
      setTempEasyTierConfigMode(result.config_mode || "params");
      setEasyTierConfigFileContent(result.config_file || "");
    });
  }, [send]);
  
  const getEasyTierStatus = useCallback(() => {
    console.log("getEasyTierStatus")
    send("getEasyTierStatus", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get EasyTier status: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      setEasyTierRunningStatus(resp.result as EasyTierRunningResponse);
    });
  }, [send]);

  const handleStartWireguard = useCallback(() => {
    if (!wireguardConfigFileContent) {
      notifications.error("Please enter WireGuard config content");
      return;
    }
    send("startWireguard", { configFile: wireguardConfigFileContent }, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to start WireGuard: ${resp.error.data || "Unknown error"}`,
        );
        setWireguardRunningStatus({ running: false });
        return;
      }
      notifications.success("WireGuard started");
      setWireguardRunningStatus({ running: true });
    });
  }, [send, wireguardConfigFileContent]);

  const handleStopWireguard = useCallback(() => {
    send("stopWireguard", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to stop WireGuard: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      notifications.success("WireGuard stopped");
      setWireguardRunningStatus({ running: false });
    });
  }, [send]);

  const handleGetWireguardLog = useCallback(() => {
    send("getWireguardLog", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get WireGuard log: ${resp.error.data || "Unknown error"}`,
        );
        setWireguardLog("");
        return;
      }
      setWireguardLog(resp.result as string);
      setShowWireguardLogModal(true);
    });
  }, [send]);

  const handleGetWireguardInfo = useCallback(() => {
    send("getWireguardInfo", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get WireGuard info: ${resp.error.data || "Unknown error"}`,
        );
        setWireguardInfo("");
        return;
      }
      setWireguardInfo(resp.result as string);
      setShowWireguardInfoModal(true);
    });
  }, [send]);

  const getWireguardConfig = useCallback(() => {
    send("getWireguardConfig", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get WireGuard config: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      const result = resp.result as WireguardConfig;
      if (result.config_file) {
        setWireguardConfigFileContent(result.config_file);
      }
    });
  }, [send]);

  const getWireguardStatus = useCallback(() => {
    send("getWireguardStatus", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get WireGuard status: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      setWireguardRunningStatus(resp.result as WireguardStatus);
    });
  }, [send]);
 
  useEffect(() => {
    getEasyTierConfig();
    getEasyTierStatus();
  }, [getEasyTierStatus, getEasyTierConfig]);

  useEffect(() => {
    getWireguardConfig();
    getWireguardStatus();
  }, [getWireguardStatus, getWireguardConfig]);
  
  useEffect(() => {
    if (tempEasyTierNetworkNodeMode === 'default') {
      setTempEasyTierNetworkNode('tcp://public.easytier.cn:11010');
    } else {
      setTempEasyTierNetworkNode('');
    }
  }, [tempEasyTierNetworkNodeMode]);

  const handleStartVnt = useCallback(() => {
    if (vntConfigMode === "file") {
      if (!vntConfigFileContent) {
        notifications.error("Please enter Vnt config file content");
        return;
      }
      setVntConfig({
        config_mode: "file",
        token: "",
        device_id: "",
        name: "",
        server_addr: "",
        config_file: vntConfigFileContent,
      });
      send("startVnt", { 
        config_mode: "file", 
        token: "", 
        device_id: "", 
        name: "", 
        server_addr: "", 
        config_file: vntConfigFileContent,
        model: tempVntModel,
        password: tempVntPassword,
      }, resp => {
        if ("error" in resp) {
          notifications.error(
            `Failed to start Vnt: ${resp.error.data || "Unknown error"}`,
          );
          setVntRunningStatus({ running: false });
          return;
        }
        notifications.success("Vnt started");
        setVntRunningStatus({ running: true });
      });
    } else {
      if (!tempVntToken) {
        notifications.error("Please enter Vnt token");
        return;
      }
      setVntConfig({
        config_mode: "params",
        token: tempVntToken,
        device_id: tempVntDeviceId,
        name: tempVntName,
        server_addr: tempVntServerAddr,
        config_file: "",
        model: tempVntModel,
        password: tempVntPassword,
      });
      send("startVnt", { 
        config_mode: "params", 
        token: tempVntToken, 
        device_id: tempVntDeviceId, 
        name: tempVntName, 
        server_addr: tempVntServerAddr, 
        config_file: "",
        model: tempVntModel,
        password: tempVntPassword,
      }, resp => {
        if ("error" in resp) {
          notifications.error(
            `Failed to start Vnt: ${resp.error.data || "Unknown error"}`,
          );
          setVntRunningStatus({ running: false });
          return;
        }
        notifications.success("Vnt started");
        setVntRunningStatus({ running: true });
      });
    }
  }, [send, vntConfigMode, tempVntToken, tempVntDeviceId, tempVntName, tempVntServerAddr, vntConfigFileContent, tempVntModel, tempVntPassword]);

  const handleStopVnt = useCallback(() => {
    send("stopVnt", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to stop Vnt: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      notifications.success("Vnt stopped");
      setVntRunningStatus({ running: false });
    });
  }, [send]);

  const handleGetVntLog = useCallback(() => {
    send("getVntLog", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get Vnt log: ${resp.error.data || "Unknown error"}`,
        );
        setVntLog("");
        return;
      }
      setVntLog(resp.result as string);
      setShowVntLogModal(true);
    });
  }, [send]);
  
  const handleGetVntInfo = useCallback(() => {
    send("getVntInfo", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get Vnt Info: ${resp.error.data || "Unknown error"}`,
        );
        setVntInfo("");
        return;
      }
      setVntInfo(resp.result as string);
      setShowVntInfoModal(true);
    });
  }, [send]);

  const getVntConfig = useCallback(() => {
    send("getVntConfig", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get Vnt config: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      const result = resp.result as VntResponse;
      setVntConfig({
        config_mode: result.config_mode || "params",
        token: result.token,
        device_id: result.device_id,
        name: result.name,
        server_addr: result.server_addr,
        config_file: result.config_file,
        model: result.model || "",
        password: result.password || "",
      });
      setVntConfigMode(result.config_mode || "params");
      if (result.config_file) {
        setVntConfigFileContent(result.config_file);
      }
      if (result.model) setTempVntModel(result.model);
      if (result.password) setTempVntPassword(result.password);
    });
  }, [send]);

  const getVntConfigFile = useCallback(() => {
    send("getVntConfigFile", {}, resp => {
      if ("error" in resp) {
        return;
      }
      const result = resp.result as string;
      if (result) {
        setVntConfigFileContent(result);
      }
    });
  }, [send]);
  
  const getVntStatus = useCallback(() => {
    send("getVntStatus", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get Vnt status: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      setVntRunningStatus(resp.result as VntRunningResponse);
    });
  }, [send]);
 
  useEffect(() => {
    getVntConfig();
    getVntStatus();
    getVntConfigFile();
  }, [getVntStatus, getVntConfig]);

  const handleStartVnt2 = useCallback(() => {
    const ctrlPort = Number(vnt2CtrlPort);
    if (!Number.isFinite(ctrlPort) || !Number.isInteger(ctrlPort) || ctrlPort < 0 || ctrlPort > 65535) {
      notifications.error("Control port must be an integer between 0 and 65535");
      return;
    }
    if (vnt2ConfigMode === "file" && !vnt2ConfigFileContent) {
      notifications.error("Please enter Vnt2 config file content");
      return;
    }
    if (vnt2ConfigMode === "sub" && !tempVnt2SubLink) {
      notifications.error("Please enter Vnt2 subscription link");
      return;
    }
    if (vnt2ConfigMode === "params" && !tempVnt2NetworkCode) {
      notifications.error("Please enter Vnt2 network code");
      return;
    }

    // Only the fields owned by the selected mode are sent; the others are cleared
    // so a stale value from another mode never leaks into the running config.
    // Device id and name are owned by parameters mode only: in subscription mode
    // the dashboard-issued link already carries the device identity, and in file
    // mode the config file does.
    const ownsIdentity = vnt2ConfigMode === "params";
    const payload = {
      config_mode: vnt2ConfigMode,
      network_code: vnt2ConfigMode === "params" ? tempVnt2NetworkCode : "",
      device_id: ownsIdentity ? tempVnt2DeviceId : "",
      name: ownsIdentity ? tempVnt2Name : "",
      server_addr: vnt2ConfigMode === "params" ? tempVnt2ServerAddr : "",
      config_file: vnt2ConfigMode === "file" ? vnt2ConfigFileContent : "",
      password: vnt2ConfigMode === "params" ? tempVnt2Password : "",
      sub_link: vnt2ConfigMode === "sub" ? tempVnt2SubLink : "",
      ctrl_port: ctrlPort,
    };

    send("startVnt2", payload, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to start Vnt2: ${resp.error.data || "Unknown error"}`,
        );
        setVnt2RunningStatus({ running: false });
        return;
      }
      notifications.success("Vnt2 started");
      setVnt2RunningStatus({ running: true });
      setVnt2Config(payload);
    });
  }, [
    send,
    vnt2ConfigMode,
    tempVnt2NetworkCode,
    tempVnt2DeviceId,
    tempVnt2Name,
    tempVnt2ServerAddr,
    tempVnt2SubLink,
    tempVnt2Password,
    vnt2ConfigFileContent,
    vnt2CtrlPort,
  ]);

  const handleStopVnt2 = useCallback(() => {
    send("stopVnt2", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to stop Vnt2: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      notifications.success("Vnt2 stopped");
      setVnt2RunningStatus({ running: false });
    });
  }, [send]);

  const handleGetVnt2Log = useCallback(() => {
    send("getVnt2Log", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get Vnt2 log: ${resp.error.data || "Unknown error"}`,
        );
        setVnt2Log("");
        return;
      }
      setVnt2Log(resp.result as string);
      setShowVnt2LogModal(true);
    });
  }, [send]);

  const handleGetVnt2Info = useCallback(() => {
    send("getVnt2Info", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get Vnt2 Info: ${resp.error.data || "Unknown error"}`,
        );
        setVnt2Info("");
        return;
      }
      setVnt2Info(resp.result as string);
      setShowVnt2InfoModal(true);
    });
  }, [send]);

  const getVnt2Config = useCallback(() => {
    send("getVnt2Config", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get Vnt2 config: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      const result = resp.result as Vnt2Response;
      const mode = result.config_mode || "params";
      setVnt2Config({
        config_mode: mode,
        network_code: result.network_code || "",
        device_id: result.device_id || "",
        name: result.name || "",
        server_addr: result.server_addr || "",
        config_file: result.config_file || "",
        sub_link: result.sub_link || "",
        password: result.password || "",
        ctrl_port: result.ctrl_port ?? null,
      });
      setVnt2ConfigMode(mode);
      if (result.network_code) setTempVnt2NetworkCode(result.network_code);
      if (result.device_id) setTempVnt2DeviceId(result.device_id);
      if (result.name) setTempVnt2Name(result.name);
      if (result.server_addr) setTempVnt2ServerAddr(result.server_addr);
      if (result.password) setTempVnt2Password(result.password);
      if (result.sub_link) setTempVnt2SubLink(result.sub_link);
      if (result.config_file) setVnt2ConfigFileContent(result.config_file);
      setVnt2CtrlPort(String(result.ctrl_port ?? 29871));
    });
  }, [send]);

  const getVnt2ConfigFile = useCallback(() => {
    send("getVnt2ConfigFile", {}, resp => {
      if ("error" in resp) {
        return;
      }
      const result = resp.result as string;
      if (result) {
        setVnt2ConfigFileContent(result);
      }
    });
  }, [send]);

  const getVnt2Status = useCallback(() => {
    send("getVnt2Status", {}, resp => {
      if ("error" in resp) {
        notifications.error(
          `Failed to get Vnt2 status: ${resp.error.data || "Unknown error"}`,
        );
        return;
      }
      setVnt2RunningStatus(resp.result as VntRunningResponse);
    });
  }, [send]);

  useEffect(() => {
    getVnt2Config();
    getVnt2Status();
    getVnt2ConfigFile();
  }, [getVnt2Status, getVnt2Config, getVnt2ConfigFile]);

  const renderVpnToolManager = (tool: ManagedVpnTool, label: string) => {
    const status = vpnToolStatusMap[tool];
    const releases = vpnToolReleasesMap[tool] || [];
    const selectedVersion = vpnToolSelectedVersionMap[tool] || "";
    const selectedRelease = releases.find(release => release.tag_name === selectedVersion);
    const selectedAsset = vpnToolSelectedAssetMap[tool] || "";
    const assets = selectedRelease?.assets || [];
    const busy = vpnToolBusyMap[tool] || false;
    const installTask = vpnToolInstallTaskMap[tool];
    const installRunning = installTask?.running === true;
    const installPanelOpen = vpnToolInstallPanelOpenMap[tool] || false;
    const isInstalled = status?.installed === true;
    const uninstallVersion = status?.current_version || status?.managed_versions?.[0] || "";
    const statusLoading = vpnToolStatusLoadingMap[tool] === true;
    // Nothing has been reported yet: the version is still being read off the device,
    // which is not the same as "not installed".
    const statusPending = status === undefined;
    const actionDisabled = busy || installRunning || statusPending;

    return (
      <div className="rounded-lg border border-slate-200 p-3 dark:border-slate-700">
        <div className="space-y-3">
          <div className="flex items-center justify-between gap-2">
            <span className="text-sm font-medium text-slate-700 dark:text-slate-300">
              {label} {$at("Version Manager")}
            </span>
            <div className="flex items-center gap-x-2">
					{/* Hide Install Actions button as requested */}
					{/* <Button
						size="SM"
						theme="light"
						text={$at("Hide Install Actions")} : $at("Show Install Actions")}
						onClick={() => {
							const nextOpen = !installPanelOpen;
							setVpnToolInstallPanelOpenMap(prev => ({ ...prev, [tool]: nextOpen }));
							if (nextOpen) {
								listVpnToolReleases(tool);
							}
						}}
						disabled={busy || installRunning}
					/> */}
            </div>
          </div>

          <div className="text-xs text-slate-500 dark:text-slate-400">
            {$at("Install Status")}:{" "}
            {statusPending ? (
              <span className="inline-flex items-center gap-x-1 align-middle">
                <LoadingSpinner className="h-3 w-3" />
                <span>{$at("Reading installed version...")}</span>
              </span>
            ) : (
              <span className="inline-flex items-center gap-x-1 align-middle">
                <span>
                  {status?.installed ? $at("Installed") : $at("Not Installed")}
                  {status?.source ? ` (${status.source})` : ""}
                </span>
                {/* A refresh of already known data keeps the old value visible. */}
                {statusLoading && <LoadingSpinner className="h-3 w-3" />}
              </span>
            )}
          </div>

          <div className="text-xs text-slate-500 dark:text-slate-400">
            {$at("Detected Version")}:{" "}
            {statusPending ? (
              <span className="inline-flex items-center gap-x-1 align-middle">
                <LoadingSpinner className="h-3 w-3" />
                <span>{$at("Reading installed version...")}</span>
              </span>
            ) : (
              <span className="inline-flex items-center gap-x-1 align-middle">
                <span>{status?.detected_version || "-"}</span>
                {statusLoading && <LoadingSpinner className="h-3 w-3" />}
              </span>
            )}
          </div>

          {installPanelOpen ? (
            <>
              <div className="text-xs text-slate-500 dark:text-slate-400">
                {$at("System Architecture")}: {vpnToolSystemInfo?.arch_label || "unknown"}
                {vpnToolSystemInfo?.arch_keywords?.length
                  ? ` (${vpnToolSystemInfo.arch_keywords.join(", ")})`
                  : ""}
              </div>
              <div className="space-y-2">
                <SettingsItem title={$at("Release Version")} description="">
                  <Select
                    className={isMobile ? "!w-full !h-[36px]" : "!w-[28%] !h-[36px]"}
                    value={selectedVersion}
                    onChange={value => handleVpnToolVersionChange(tool, value)}
                    options={releases.map(release => ({
                      value: release.tag_name,
                      label: release.tag_name,
                    }))}
                  />
                </SettingsItem>
                <SettingsItem title={$at("Release Asset")} description="">
                  <Select
                    className={isMobile ? "!w-full !h-[36px]" : "!w-[60%] !h-[36px]"}
                    value={selectedAsset}
                    onChange={value => setVpnToolSelectedAssetMap(prev => ({ ...prev, [tool]: value }))}
                    options={assets.map(asset => ({
                      value: asset.url,
                      label: `${asset.arch_match ? "[ARCH OK] " : ""}${asset.name}`,
                    }))}
                  />
                </SettingsItem>
              </div>
              <div className="flex items-center gap-x-2">
                {isInstalled ? (
                  <>
                    <Button
                      size="SM"
                      theme="primary"
                      text={$at("Update")}
                      onClick={() => handleInstallVpnTool(tool)}
                      disabled={actionDisabled || !selectedVersion || !selectedAsset}
                    />
                    <Button
                      size="SM"
                      theme="danger"
                      text={$at("Uninstall")}
                      onClick={() => handleUninstallVpnToolVersion(tool, uninstallVersion)}
                      disabled={actionDisabled || !uninstallVersion}
                    />
                  </>
                ) : (
                  <Button
                    size="SM"
                    theme="primary"
                    text={$at("Install")}
                    onClick={() => handleInstallVpnTool(tool)}
                    disabled={actionDisabled || !selectedVersion || !selectedAsset}
                  />
                )}
              </div>
              {installRunning && installTask ? (
                <div className="space-y-2 rounded border border-slate-200 p-2 dark:border-slate-700">
                  <div className="text-xs text-slate-500 dark:text-slate-400">
                    {$at("Install Task")}: {installTask.message || "-"}
                    {installTask.error ? ` (${installTask.error})` : ""}
                  </div>
                  <div className="h-2 w-full rounded bg-slate-200 dark:bg-slate-700">
                    <div
                      className="h-2 rounded bg-blue-500 transition-all"
                      style={{ width: `${Math.max(0, Math.min(100, Math.round((installTask.progress || 0) * 100)))}%` }}
                    />
                  </div>
                  <div className="text-xs text-slate-500 dark:text-slate-400">
                    {$at("Progress")}: {Math.max(0, Math.min(100, Math.round((installTask.progress || 0) * 100)))}%
                  </div>
                  {!!installTask.logs?.length && (
                    <pre className="max-h-36 overflow-auto rounded bg-slate-50 p-2 text-[11px] text-slate-600 dark:bg-slate-900 dark:text-slate-300">
                      {installTask.logs.join("\n")}
                    </pre>
                  )}
                </div>
              ) : null}
              {status?.managed_versions?.length ? (
                <div className="text-xs text-slate-500 dark:text-slate-400">
                  {$at("Installed Versions")}: {status.managed_versions.join(", ")}
                </div>
              ) : null}
            </>
          ) : null}
        </div>
      </div>
    );
  };


  if (!dataLoaded) {
    return (
      <div className="space-y-4">
        <SettingsPageHeader
          title={$at("Access")}
          description={$at("Manage the Access Control of the device")}
        />
        <div className="flex items-center justify-center py-12">
          <LoadingSpinner className="h-6 w-6" />
        </div>
      </div>
    );
  }

  return (
    <div className="space-y-4">
      <SettingsPageHeader
        title={$at("Access")}
        description={$at("Manage the Access Control of the device")}
      />

      {loaderData?.authMode && (
        <>
          <div className="space-y-4">
            <SettingsSectionHeader
              title={$at("Local")}
              description={$at("Manage the mode of local access to the device")}
            />
            <>
              <SettingsItem
                title={$at("Force HTTP Transmission")}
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

              <WebRtcUdpPorts />

              <SettingsItem
                title={$at("HTTPS Mode")}
                description={$at("Configure secure HTTPS access to your device")}
              >
                <Select
                  className={isMobile ? "!w-full !h-[36px]" : "!w-[28%] !h-[36px]"}
                  value={tlsMode===""?"disabled":tlsMode}
                  onChange={e => handleTlsModeChange(e)}
                  options={[
                    { value: "disabled", label: "Disabled" },
                    { value: "self-signed", label: "Self-signed" },
                    { value: "custom", label: "Custom" },
                  ]}
                />
              </SettingsItem>

              {tlsMode === "custom" && (
                <div className="mt-4 space-y-4">
                  <div className="space-y-4">
                    <SettingsItem
                      title={$at("TLS Certificate")}
                      description={$at("Paste your TLS certificate below. For certificate chains, include the entire chain (leaf, intermediate, and root certificates).")}
                    />
                    <div className="space-y-4">
                      <TextAreaWithLabel
                        label={$at("Certificate")}
                        rows={3}
                        placeholder={
                          $at("-----BEGIN CERTIFICATE-----\n...\n-----END CERTIFICATE-----")
                        }
                        value={tlsCert}
                        onChange={e => handleTlsCertChange(e.target.value)}
                      />
                    </div>

                    <div className="space-y-4">
                      <div className="space-y-4">
                        <TextAreaWithLabel
                          label={$at("Private Key")}
                          description={$at("For security reasons, it will not be displayed after saving.")}
                          rows={3}
                          placeholder={
                            $at("-----BEGIN PRIVATE KEY-----\n...\n-----END PRIVATE KEY-----")
                          }
                          value={tlsKey}
                          onChange={e => handleTlsKeyChange(e.target.value)}
                        />
                      </div>
                    </div>
                  </div>
                  <div className="flex items-center gap-x-2">
                    <Button
                      size="SM"
                      theme="primary"
                      text={$at("Update TLS Settings")}
                      onClick={handleCustomTlsUpdate}
                    />
                  </div>
                </div>
              )}

              <SettingsItem
                title={$at("Authentication Mode")}
                description={`${$at("Current mode:")} ${loaderData.authMode === "password" ? $at("Password protected") : $at("No password")}`}
              >
                {loaderData.authMode === "password" ? (
                  <AntdButton
                    type="primary"
                    onClick={() => {
                      setModalView("deletePassword");
                      setOpenDialog(true);
                    }}
                    className={isMobile ? "w-full" : ""}
                  >{$at("Disable Protection")}</AntdButton>
                ) : (
                  <AntdButton
                    type="primary"
                    onClick={() => {
                      setModalView("createPassword");
                      setOpenDialog(true);  
                    }}
                    className={isMobile ? "w-full" : ""}
                  >{$at("Enable Password")}</AntdButton>
                )}
              </SettingsItem>
            </>

            {loaderData.authMode === "password" && (
              <SettingsItem
                title={$at("Change Password")}
                description={$at("Update your device access password")}
              >
                <AntdButton
                  type="primary"
                  onClick={() => {
                    setModalView("updatePassword");
                    setOpenDialog(true);
                  }}
                  className={isMobile ? "w-full" : ""}
                  >
                    {$at("Change Password")}
                  </AntdButton>
              </SettingsItem>
            )}

            {loaderData.authMode === "password" && (
              <SettingsItem
                title={$at("Two-Factor Authentication")}
                description={
                  loaderData.totpEnabled
                    ? $at("Enabled. Local logins require a code from your authenticator app.")
                    : $at("Require a one-time code from an authenticator app at every local login.")
                }
              >
                <AntdButton
                  type="primary"
                  onClick={() => {
                    setModalView(loaderData.totpEnabled ? "totpDisable" : "totpEnable");
                    setOpenDialog(true);
                  }}
                  className={isMobile ? "w-full" : ""}
                >
                  {loaderData.totpEnabled ? $at("Disable 2FA") : $at("Enable 2FA")}
                </AntdButton>
              </SettingsItem>
            )}

            <FirewallSettings />

          </div>
          <div className="h-px w-full bg-slate-800/10 dark:bg-slate-300/20" />
        </>
      )}

      <div className="space-y-4">
        <SettingsSectionHeader
          title={$at("WebRTC Servers")}
          description={$at("STUN and TURN servers used for peer connections")}
        />
        <GridCard>
          <AutoHeight>
            <div className="space-y-4 p-4">
              <WebRtcServersSettings />
            </div>
          </AutoHeight>
        </GridCard>
      </div>

      <div className="space-y-4">
        <SettingsSectionHeader
          title={$at("Remote")}
          description={$at("Manage the mode of Remote access to the device")}
        />

        {/* Tabs style from /home/cro/kvm_ui_251209/ui/src/second/components_setting/AccessContent/ */}
        <div className="overflow-x-auto pb-2">
          <div className="flex min-w-max">
            {[
              { id: "tailscale", label: "Tailscale", logo: tailscaleLogo },
              { id: "zerotier", label: "ZeroTier", logo: zerotierLogo },
              { id: "wireguard", label: "WireGuard", logo: wireguardLogo },
              { id: "easytier", label: "EasyTier", logo: easytierLogo },
              { id: "vnt", label: "Vnt", logo: vntLogo },
              { id: "vnt2", label: "Vnt2", logo: vntLogo },
              { id: "cloudflared", label: "CloudFlare", logo: cloudflareLogo },
				      { id: "frp", label: "Frp", logo: frpLogo },
              { id: "nps", label: "NPS", logo: npsLogo },
				      { id: "netbird", label: "NetBird", logo: netbirdLogo },
            ].map((tab) => (
              <button
                key={tab.id}
                onClick={() => setActiveTab(tab.id)}
                className={`
                  flex-1 min-w-[120px] px-6 py-3 text-sm font-medium transition-all duration-200 border-y border-r first:border-l first:rounded-l-lg last:rounded-r-lg flex items-center justify-center gap-2
                  ${
                    activeTab === tab.id
                      ? "!bg-[rgba(22,152,217,1)] dark:!bg-[rgba(45,106,229,1))] !text-white border-[rgba(22,152,217,1)] dark:border-[rgba(45,106,229,1)]"
                      : "bg-transparent text-slate-600 dark:text-slate-400 border-slate-200 dark:border-slate-700 hover:border-[rgba(22,152,217,1)] dark:hover:border-[rgba(45,106,229,1)] hover:text-[rgba(22,152,217,1)] dark:hover:text-[rgba(45,106,229,1)]"
                  }
                `}
              >
                {tab.logo && (
                  <span
                    style={{
                      flex: "none",
                      display: "inline-flex",
                      alignItems: "center",
                      justifyContent: "center",
                      width: 20,
                      height: 20,
                      borderRadius: 4,
                      // A light chip keeps dark marks (Tailscale) readable in the dark theme.
                      backgroundColor: "#fff",
                    }}
                  >
                    <img src={tab.logo} alt="" width={16} height={16} style={{ display: "block", objectFit: "contain" }} />
                  </span>
                )}
                {tab.label}
              </button>
            ))}
          </div>
        </div>

        <div>
          {activeVpnAutoStartStatus?.status === "failed" && (
            <div className="mb-4 rounded-md border border-red-300/60 bg-red-50/80 p-3 dark:border-red-700/60 dark:bg-red-950/20">
              <div className="text-sm font-medium text-red-700 dark:text-red-300">
                Auto start failed
              </div>
              <div className="mt-1 text-xs text-red-600 dark:text-red-400">
                {`Tool: ${activeVpnAutoStartStatus.tool} | Attempts: ${activeVpnAutoStartStatus.attempts} | Retries: ${activeVpnAutoStartStatus.maxRetries}`}
              </div>
              {activeVpnAutoStartStatus.lastError && (
                <pre className="mt-2 whitespace-pre-wrap break-all text-xs text-red-700 dark:text-red-300">
                  {activeVpnAutoStartStatus.lastError}
                </pre>
              )}
            </div>
          )}

          {activeTab === "tailscale" && (
                <AutoHeight>
                  <GridCard>
                    <div className="p-4">
                      <div className="space-y-4">
                        {/* Experimental Badge */}
                        <div>
                          <span className="inline-flex items-center rounded border border-red-500 px-2 py-0.5 text-xs font-medium text-red-600 dark:text-red-400">
                            Experimental
                          </span>
                        </div>

                        {tailScaleBusy && (
                          <div className="flex items-center text-[rgba(22,152,217,1)] dark:text-[rgba(45,106,229,1)]">
                            <LoadingSpinner className="h-4 w-4" />
                          </div>
                        )}

                        <div className={tailScaleBusy ? "pointer-events-none opacity-50" : ""}>
                          {/* TailScale use xEdge server - checkbox on the right */}
                          <div className="flex items-center justify-between">
                            <span className="text-sm text-slate-700 dark:text-slate-300">
                              {$at("Tailscale use xEdge server")}
                            </span>
                            <Checkbox
                              disabled={tailScaleBusy || tailScaleConnectionState !== "disconnected"}
                              checked={tailScaleXEdge}
                              onChange={e => {
                                if (tailScaleConnectionState !== "disconnected") {
                                  notifications.error("TailScale is running and this setting cannot be modified");
                                  return;
                                }
                                handleTailScaleXEdgeChange(e.target.checked);
                              }}
                            />
                          </div>

                          {tailScaleConnectionState === "connecting" && (
                            <div className="flex items-center justify-between gap-x-2">
                              <p className="text-slate-700 dark:text-slate-300">Connecting...</p>
                              <Button
                                size="SM"
                                theme="light"
                                text={$at("Cancel")}
                                onClick={handleTailScaleCancel}
                                disabled={isDisconnecting}
                              />
                            </div>
                          )}

                          {tailScaleConnectionState === "connected" && (
                            <div className="space-y-4">
                              <div className="flex items-center gap-x-2 justify-between">
                                {tailScaleLoginUrl && (
                                  <p className="text-slate-700 dark:text-slate-300">{$at("Login URL:")} <a href={tailScaleLoginUrl} target="_blank" rel="noopener noreferrer" className="text-blue-600 dark:text-blue-400">LoginUrl</a></p>
                                )}
                                {!tailScaleLoginUrl && (
                                  <p className="text-slate-700 dark:text-slate-300">{$at("Wait to obtain the Login URL")}</p>
                                )}
                                <Button
                                  size="SM"
                                  theme="danger"
                                  text={isDisconnecting ? $at("Quitting...") : $at("Quit")}
                                  onClick={handleTailScaleLogout}
                                  disabled={isDisconnecting === true || tailScaleActionLoading}
                                />
                              </div>
                            </div>
                          )}

                          {tailScaleConnectionState === "logined" && (
                            <div className="space-y-4">
                              {/* IP and Quit button on the same line */}
                              <div className="flex items-center justify-between">
                                <span className="text-sm text-slate-700 dark:text-slate-300">
                                  IP: {tailScaleIP}
                                </span>
                                <Button
                                  size="SM"
                                  theme="danger"
                                  text={isDisconnecting ? $at("Quitting...") : $at("Quit")}
                                  onClick={handleTailScaleLogout}
                                  disabled={isDisconnecting === true || tailScaleActionLoading}
                                />
                              </div>
                            </div>
                          )}

                          {tailScaleConnectionState === "closed" && (
                            <div className="text-sm text-red-600 dark:text-red-400">
                              <p>Connect fail, please retry</p>
                            </div>
                          )}

                          {((tailScaleConnectionState === "disconnected") || (tailScaleConnectionState === "closed")) && (
                            <Button
                              size="SM"
                              theme="primary"
                              text={$at("Enable")}
                              onClick={handleTailScaleLogin}
                              disabled={tailScaleBusy}
                            />
                          )}
                        </div>
                      </div>
                    </div>
                  </GridCard>
                </AutoHeight>
          )}

          {activeTab === "zerotier" && (
                <AutoHeight>
                  <GridCard>
                    <div className="p-4">
                      <div className="space-y-4">
                        {/* Experimental Badge */}
                        <div>
                          <span className="inline-flex items-center rounded border border-red-500 px-2 py-0.5 text-xs font-medium text-red-600 dark:text-red-400">
                            Experimental
                          </span>
                        </div>

                        {zeroTierConnectionState === "connecting" && (
                          <div className="text-sm text-slate-700 dark:text-slate-300">
                            <p>{$at("Connecting...")}</p>
                          </div>
                        )}

                        {zeroTierConnectionState === "connected" && (
                          <div className="flex-1 space-y-2">
                            <div className="flex justify-between border-slate-800/10 pt-2 dark:border-slate-300/20">
                              <span className="text-sm text-slate-600 dark:text-slate-400">
                                {$at("Network ID")}
                              </span>
                              <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                {zeroTierNetworkID}
                              </span>
                            </div>
                            <div className="flex items-center gap-x-2">
                              <Button
                                size="SM"
                                theme="danger"
                                text={$at("Quit")}
                                onClick={handleZeroTierLogout}
                              />
                            </div>
                          </div>
                        )}

                        {zeroTierConnectionState === "logined" && (
                          <div className="flex-1 space-y-2">
                            <div className="flex justify-between border-slate-800/10 pt-2 dark:border-slate-300/20">
                              <span className="text-sm text-slate-600 dark:text-slate-400">
                                {$at("Network ID")}
                              </span>
                              <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                {zeroTierNetworkID}
                              </span>
                            </div>
                            <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                              <span className="text-sm text-slate-600 dark:text-slate-400">
                                {$at("Network IP")}
                              </span>
                              <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                {zeroTierIP}
                              </span>
                            </div> 
                            <div className="flex items-center gap-x-2">
                              <Button
                                size="SM"
                                theme="danger"
                                text={$at("Quit")}
                                onClick={handleZeroTierLogout}
                              />
                            </div>                
                          </div>
                        )}

                        {zeroTierConnectionState === "closed" && (
                          <div className="flex items-center gap-x-2 justify-between">
                            <p>{$at("Connect fail, please retry")}</p>
                            <Button
                              size="SM"
                              theme="light"
                              text={$at("Retry")}
                              onClick={handleZeroTierLogout}
                            /> 
                          </div>
                        )}

                        {(zeroTierConnectionState === "disconnected") && (
                          <div className="flex items-end gap-x-2">
                            <InputFieldWithLabel
                              size="SM"
                              label={$at("Network ID")}
                              value={tempNetworkID}
                              onChange={handleZeroTierNetworkIdChange}
                              placeholder={$at("Enter ZeroTier Network ID")}
                            />
                            <Button
                              size="SM"
                              theme="primary"
                              text={$at("Join in")}
                              onClick={handleZeroTierLogin}
                            />
                          </div> 
                        )}
                      </div>
                    </div>
                  </GridCard>
                </AutoHeight>
          )}

          {activeTab === "wireguard" && (
                <AutoHeight>
                  <GridCard>
                    <div className="p-4">
                      <div className="space-y-4">
                        <ConfigTemplateField
                          label={$at("Edit wg0.conf")}
                          template={WIREGUARD_CONF_TEMPLATE}
                          value={wireguardConfigFileContent || ""}
                          rows={10}
                          readOnly={wireguardRunningStatus.running}
                          onChange={setWireguardConfigFileContent}
                        />
                        <div className="flex items-center gap-x-2">
                          {wireguardRunningStatus.running ? (
                            <div className="flex items-center gap-x-2">
                              <Button
                                size="SM"
                                theme="danger"
                                text={$at("Stop")}
                                onClick={handleStopWireguard}
                              />
                              <Button
                                size="SM"
                                theme="light"
                                text={$at("Log")}
                                onClick={handleGetWireguardLog}
                              />
                              <Button
                                size="SM"
                                theme="light"
                                text={$at("Status")}
                                onClick={handleGetWireguardInfo}
                              />
                            </div>
                          ) : (
                            <Button
                              size="SM"
                              theme="primary"
                              text={$at("Start")}
                              onClick={handleStartWireguard}
                            />
                          )}
                        </div>
                      </div>
                    </div>
                  </GridCard>
                </AutoHeight>
          )}

          {activeTab === "easytier" && (
                <AutoHeight>
                  <GridCard>
                    <div className="p-4">
                      <div className="space-y-4">
                        {renderVpnToolManager("easytier", "EasyTier")}
                        { easyTierRunningStatus.running ? (  
                          <div className="flex-1 space-y-2">
                            <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                              <span className="text-sm text-slate-600 dark:text-slate-400">
                                {$at("Config Mode")}
                              </span>
                              <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                {easyTierConfig.config_mode === "file"
                                  ? $at("Config File")
                                  : $at("Parameters")}
                              </span>
                            </div>
                            {easyTierConfig.config_mode !== "file" && (
                              <>
                            <div className="flex justify-between border-slate-800/10 pt-2 dark:border-slate-300/20">
                              <span className="text-sm text-slate-600 dark:text-slate-400">
                                {$at("Network Node")}
                              </span>
                              <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                {easyTierConfig.node || tempEasyTierNetworkNode}
                              </span>
                            </div>
                            <div className="flex justify-between border-slate-800/10 pt-2 dark:border-slate-300/20">
                              <span className="text-sm text-slate-600 dark:text-slate-400">
                                {$at("Network Name")}
                              </span>
                              <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                {easyTierConfig.name || tempEasyTierNetworkName}
                              </span>
                            </div>
                            <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                              <span className="text-sm text-slate-600 dark:text-slate-400">
                                {$at("Network Secret")}
                              </span>
                              <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                {easyTierConfig.secret || tempEasyTierNetworkSecret}
                              </span>
                            </div>
                              </>
                            )}
                            
                            <div className="flex items-center gap-x-2">
                              <Button
                                size="SM"
                                theme="danger"
                                text={$at("Stop")}
                                onClick={handleStopEasyTier}
                              />
                              <Button
                                size="SM"
                                theme="light"
                                text={$at("Log")}
                                onClick={handleGetEasyTierLog}
                              />
                              <Button
                                size="SM"
                                theme="light"
                                text={$at("Node Info")}
                                onClick={handleGetEasyTierNodeInfo}
                              />
                            </div>
                          </div>
                        ) : (
                          <div className="space-y-4"> 
                            <div className="space-y-4">
                              <SettingsItem
                                title={$at("Config Mode")}
                                description=""
                              >
                                <Select
                                  className={isMobile ? "!w-full !h-[36px]" : "!w-[28%] !h-[36px]"}
                                  value={tempEasyTierConfigMode}
                                  onChange={e => setTempEasyTierConfigMode(e)}
                                  options={[
                                    { value: "params", label: $at("Parameters") },
                                    { value: "file", label: $at("Config File") },
                                  ]}
                                />
                              </SettingsItem>
                            </div>
                            {tempEasyTierConfigMode === "file" ? (
                              <ConfigTemplateField
                                label={$at("Edit easytier config (TOML)")}
                                description={$at("Passed to easytier-core -c; every other parameter is ignored.")}
                                template={EASYTIER_TOML_TEMPLATE}
                                value={easyTierConfigFileContent || ""}
                                onChange={setEasyTierConfigFileContent}
                              />
                            ) : (
                              <>
                            <div className="space-y-4">
                              <SettingsItem
                                title={$at("Network Node (Optional)")}
                                description=""
                              >
                                <Select
                                  className={isMobile ? "!w-full !h-[36px]" : "!w-[28%] !h-[36px]"} 
                                  value={tempEasyTierNetworkNodeMode}
                                  onChange={e => setTempEasyTierNetworkNodeMode(e)}
                                  options={[
                                    { value: "default", label: $at("Default") },
                                    { value: "custom", label: $at("Custom") },
                                  ]}
                                />
                              </SettingsItem>
                            </div> 
                            {tempEasyTierNetworkNodeMode === "custom" && (
                              <div className="flex items-end gap-x-2">
                                <InputFieldWithLabel
                                  size="SM"
                                  label={$at("Network Node (Optional)")}
                                  value={tempEasyTierNetworkNode}
                                  onChange={e => setTempEasyTierNetworkNode(e.target.value)}
                                  placeholder={$at("Enter EasyTier Network Node")}
                                />
                              </div>
                            )}
                            <div className="flex items-end gap-x-2">
                              <InputFieldWithLabel
                                size="SM"
                                label={$at("Network Name (Required)")}
                                value={tempEasyTierNetworkName}
                                onChange={e => setTempEasyTierNetworkName(e.target.value)}
                                placeholder={$at("Enter EasyTier Network Name")}
                              />
                            </div> 
                            <div className="flex items-end gap-x-2">
                              <InputFieldWithLabel
                                size="SM"
                                label={$at("Network Secret (Optional)")}
                                value={tempEasyTierNetworkSecret}
                                onChange={e => setTempEasyTierNetworkSecret(e.target.value)}
                                placeholder={$at("Enter EasyTier Network Secret")}
                              />
                            </div> 
                              </>
                            )}

                            <div className="flex items-center gap-x-2">
                              <Button
                                size="SM"
                                theme="primary"
                                text={$at("Start")}
                                onClick={handleStartEasyTier}
                              />
                            </div>
                          </div>
                        )} 
                      </div>
                    </div>
                  </GridCard>
                </AutoHeight>
          )}

          {activeTab === "vnt" && (
                <AutoHeight>
                  <GridCard>
                    <div className="p-4">
                      <div className="space-y-4">
                        {renderVpnToolManager("vnt", "Vnt")}
                        { vntRunningStatus.running ? (  
  
                          <div className="flex-1 space-y-2">
                            <div className="flex justify-between border-slate-800/10 pt-2 dark:border-slate-300/20">
                              <span className="text-sm text-slate-600 dark:text-slate-400">
                                {$at("Config Mode")}
                              </span>
                              <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                {vntConfig.config_mode === "file" ? $at("Config File") : $at("Parameters")}
                              </span>
                            </div>
                            
                            {vntConfig.config_mode === "file" ? (
                              <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                                <span className="text-sm text-slate-600 dark:text-slate-400">
                                  {$at("Config")}
                                </span>
                                <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                  {$at("Using config file")}
                                </span>
                              </div>
                            ) : (
                              <>
                                <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                                  <span className="text-sm text-slate-600 dark:text-slate-400">
                                    {$at("Token")}
                                  </span>
                                  <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                    {vntConfig.token || tempVntToken}
                                  </span>
                                </div>
                                {(vntConfig.device_id || tempVntDeviceId) && (
                                  <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                                    <span className="text-sm text-slate-600 dark:text-slate-400">
                                      {$at("Device ID")}
                                    </span>
                                    <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                      {vntConfig.device_id || tempVntDeviceId}
                                    </span>
                                  </div>
                                )}
                                {(vntConfig.name || tempVntName) && (
                                  <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                                    <span className="text-sm text-slate-600 dark:text-slate-400">
                                      {$at("Name")}
                                    </span>
                                    <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                      {vntConfig.name || tempVntName}
                                    </span>
                                  </div>
                                )}
                                {(vntConfig.server_addr || tempVntServerAddr) && (
                                  <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                                    <span className="text-sm text-slate-600 dark:text-slate-400">
                                      {$at("Server Address")}
                                    </span>
                                    <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                      {vntConfig.server_addr || tempVntServerAddr}
                                    </span>
                                  </div>
                                )}
                              </>
                            )}
                            
                            <div className="flex items-center gap-x-2">
                              <Button
                                size="SM"
                                theme="danger"
                                text={$at("Stop")}
                                onClick={handleStopVnt}
                              />
                              <Button
                                size="SM"
                                theme="light"
                                text={$at("Log")}
                                onClick={handleGetVntLog}
                              />
                              <Button
                                size="SM"
                                theme="light"
                                text={$at("Info")}
                                onClick={handleGetVntInfo}
                              />
                            </div>
                          </div>
                        ) : (
                          <div className="space-y-4">
                            {/* Config Mode Selector */}
                            <div className="space-y-4">
                              <SettingsItem
                                title={$at("Config Mode")}
                                description=""
                              >
                                <Select
                                  className={isMobile ? "!w-full !h-[36px]" : "!w-[28%] !h-[36px]"}  
                                  value={vntConfigMode}
                                  onChange={e => setVntConfigMode(e)}
                                  options={[
                                    { value: "params", label: $at("Parameters") },
                                    { value: "file", label: $at("Config File") },
                                  ]}
                                />
                              </SettingsItem>
                            </div>
                            
                            {vntConfigMode === "file" ? (
                              // Config File Mode
                              <div className="space-y-4">
                                <ConfigTemplateField
                                  label={$at("Edit vnt.ini")}
                                  description={$at("The content is YAML, the .ini suffix is historical.")}
                                  template={VNT_INI_TEMPLATE}
                                  value={vntConfigFileContent || ""}
                                  rows={10}
                                  onChange={setVntConfigFileContent}
                                />
                              </div>
                            ) : (
                              // Parameters Mode
                              <div className="space-y-4">
                                <div className="flex items-end gap-x-2">
                                  <InputFieldWithLabel
                                    size="SM"
                                    label={$at("Token (Required)")}
                                    value={tempVntToken}
                                    onChange={e => setTempVntToken(e.target.value)}
                                    placeholder={$at("Enter Vnt Token")}
                                  />
                                </div> 
                                <div className="flex items-end gap-x-2">
                                  <InputFieldWithLabel
                                    size="SM"
                                    label={$at("Device ID (Optional)")}
                                    value={tempVntDeviceId}
                                    onChange={e => setTempVntDeviceId(e.target.value)}
                                    placeholder={$at("Enter Device ID")}
                                  />
                                </div>
                                <div className="flex items-end gap-x-2">
                                  <InputFieldWithLabel
                                    size="SM"
                                    label={$at("Name (Optional)")}
                                    value={tempVntName}
                                    onChange={e => setTempVntName(e.target.value)}
                                    placeholder={$at("Enter Device Name")}
                                  />
                                </div>
                                <div className="flex items-end gap-x-2">
                                  <InputFieldWithLabel
                                    size="SM"
                                    label={$at("Server Address (Optional)")}
                                    value={tempVntServerAddr}
                                    onChange={e => setTempVntServerAddr(e.target.value)}
                                    placeholder={$at("Enter Server Address")}
                                  />
                                </div>
                                
                                <div className="space-y-4">
                                  <SettingsItem
                                    title={$at("Encryption Algorithm")}
                                    description=""
                                  >
                                    <Select
                                      className={isMobile ? "!w-full !h-[36px]" : "!w-[28%] !h-[36px]"}
                                      value={tempVntModel}
                                      onChange={e => setTempVntModel(e)}
                                      options={[
                                        { value: "aes_gcm", label: "aes_gcm" },
                                        { value: "chacha20_poly1305", label: "chacha20_poly1305" },
                                        { value: "chacha20", label: "chacha20" },
                                        { value: "aes_cbc", label: "aes_cbc" },
                                        { value: "aes_ecb", label: "aes_ecb" },
                                        { value: "sm4_cbc", label: "sm4_cbc" },
                                        { value: "xor", label: "xor" },
                                      ]}
                                    />
                                  </SettingsItem>
                                </div>
                                
                                <div className="flex items-end gap-x-2">
                                  <InputFieldWithLabel
                                    size="SM"
                                    type="password"
                                    label={$at("Password(Optional)")}
                                    value={tempVntPassword}
                                    onChange={e => setTempVntPassword(e.target.value)}
                                    placeholder={$at("Enter Vnt Password")}
                                  />
                                </div>
                              </div>
                            )}
                            
                            <div className="flex items-center gap-x-2">
                              <Button
                                size="SM"
                                theme="primary"
                                text={$at("Start")}
                                onClick={handleStartVnt}
                              />
                            </div>
                          </div>
                        )} 
                      </div>
                    </div>
                  </GridCard>
                </AutoHeight>
          )}

          {activeTab === "vnt2" && (
            <AutoHeight>
              <GridCard>
                <div className="p-4">
                  <div className="space-y-4">
                    {renderVpnToolManager("vnt2", "Vnt2")}
                    { vnt2RunningStatus.running ? (
                      <div className="flex-1 space-y-2">
                        <div className="flex justify-between border-slate-800/10 pt-2 dark:border-slate-300/20">
                          <span className="text-sm text-slate-600 dark:text-slate-400">
                            {$at("Config Mode")}
                          </span>
                          <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                            {vnt2Config.config_mode === "file"
                              ? $at("Config File")
                              : vnt2Config.config_mode === "sub"
                                ? $at("Subscription")
                                : $at("Parameters")}
                          </span>
                        </div>

                        {vnt2Config.config_mode === "sub" ? (
                          <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                            <span className="text-sm text-slate-600 dark:text-slate-400">
                              {$at("Config")}
                            </span>
                            <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                              {$at("Using subscription")}
                            </span>
                          </div>
                        ) : vnt2Config.config_mode === "file" ? (
                          <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                            <span className="text-sm text-slate-600 dark:text-slate-400">
                              {$at("Config")}
                            </span>
                            <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                              {$at("Using config file")}
                            </span>
                          </div>
                        ) : (
                          <>
                            <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                              <span className="text-sm text-slate-600 dark:text-slate-400">
                                {$at("Network Code")}
                              </span>
                              <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                {vnt2Config.network_code || tempVnt2NetworkCode}
                              </span>
                            </div>
                            {(vnt2Config.device_id || tempVnt2DeviceId) && (
                              <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                                <span className="text-sm text-slate-600 dark:text-slate-400">
                                  {$at("Device ID")}
                                </span>
                                <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                  {vnt2Config.device_id || tempVnt2DeviceId}
                                </span>
                              </div>
                            )}
                            {(vnt2Config.name || tempVnt2Name) && (
                              <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                                <span className="text-sm text-slate-600 dark:text-slate-400">
                                  {$at("Name")}
                                </span>
                                <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                  {vnt2Config.name || tempVnt2Name}
                                </span>
                              </div>
                            )}
                            {(vnt2Config.server_addr || tempVnt2ServerAddr) && (
                              <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                                <span className="text-sm text-slate-600 dark:text-slate-400">
                                  {$at("Server Address")}
                                </span>
                                <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                                  {vnt2Config.server_addr || tempVnt2ServerAddr}
                                </span>
                              </div>
                            )}
                          </>
                        )}

                        <div className="flex justify-between border-t border-slate-800/10 pt-2 dark:border-slate-300/20">
                          <span className="text-sm text-slate-600 dark:text-slate-400">
                            {$at("Control Port")}
                          </span>
                          <span className="text-right text-sm font-medium text-slate-900 dark:text-slate-100">
                            {vnt2Config.ctrl_port === 0 ? $at("Disabled") : vnt2Config.ctrl_port ?? 29871}
                          </span>
                        </div>

                        <div className="flex items-center gap-x-2">
                          <Button
                            size="SM"
                            theme="danger"
                            text={$at("Stop")}
                            onClick={handleStopVnt2}
                          />
                          <Button
                            size="SM"
                            theme="light"
                            text={$at("Log")}
                            onClick={handleGetVnt2Log}
                          />
                          <Button
                            size="SM"
                            theme="light"
                            text={$at("Info")}
                            disabled={vnt2Config.ctrl_port === 0}
                            onClick={handleGetVnt2Info}
                          />
                        </div>
                      </div>
                    ) : (
                      <div className="space-y-4">
                        <div className="space-y-4">
                          <SettingsItem title={$at("Config Mode")} description="">
                            <Select
                              className={isMobile ? "!w-full !h-[36px]" : "!w-[28%] !h-[36px]"}
                              value={vnt2ConfigMode}
                              onChange={e => setVnt2ConfigMode(e)}
                              options={[
                                { value: "params", label: $at("Parameters") },
                                { value: "file", label: $at("Config File") },
                                { value: "sub", label: $at("Subscription") },
                              ]}
                            />
                          </SettingsItem>
                        </div>

                        <div className="flex items-end gap-x-2">
                          <InputFieldWithLabel
                            size="SM"
                            type="number"
                            label={$at("Control Port (0 = disabled)")}
                            value={vnt2CtrlPort}
                            onChange={e => setVnt2CtrlPort(e.target.value)}
                            placeholder="29871"
                          />
                        </div>

                        {vnt2ConfigMode === "file" && (
                          <p className="-mt-2 text-xs text-gray-500 dark:text-gray-400">
                            {$at("Overrides ctrl_port in the config file, which is ignored at runtime.")}
                          </p>
                        )}

                        {vnt2ConfigMode === "file" ? (
                          <div className="space-y-4">
                            <ConfigTemplateField
                              label={$at("Edit vnt2 config (TOML)")}
                              template={VNT2_TOML_TEMPLATE}
                              value={vnt2ConfigFileContent || ""}
                              rows={10}
                              onChange={setVnt2ConfigFileContent}
                            />
                          </div>
                        ) : vnt2ConfigMode === "sub" ? (
                          <div className="space-y-4">
                            <div className="flex items-end gap-x-2">
                              <InputFieldWithLabel
                                size="SM"
                                label={$at("Subscription Link (Required)")}
                                value={tempVnt2SubLink}
                                onChange={e => setTempVnt2SubLink(e.target.value)}
                                placeholder={$at("Enter subscription link")}
                              />
                            </div>
                          </div>
                        ) : (
                          <div className="space-y-4">
                            <div className="flex items-end gap-x-2">
                              <InputFieldWithLabel
                                size="SM"
                                label={$at("Network Code (Required)")}
                                value={tempVnt2NetworkCode}
                                onChange={e => setTempVnt2NetworkCode(e.target.value)}
                                placeholder={$at("Enter Network Code")}
                              />
                            </div>
                            <div className="flex items-end gap-x-2">
                              <InputFieldWithLabel
                                size="SM"
                                label={$at("Device ID (Optional)")}
                                value={tempVnt2DeviceId}
                                onChange={e => setTempVnt2DeviceId(e.target.value)}
                                placeholder={$at("Enter Device ID")}
                              />
                            </div>
                            <div className="flex items-end gap-x-2">
                              <InputFieldWithLabel
                                size="SM"
                                label={$at("Name (Optional)")}
                                value={tempVnt2Name}
                                onChange={e => setTempVnt2Name(e.target.value)}
                                placeholder={$at("Enter Device Name")}
                              />
                            </div>
                            <div className="flex items-end gap-x-2">
                              <InputFieldWithLabel
                                size="SM"
                                label={$at("Server Address (Optional)")}
                                value={tempVnt2ServerAddr}
                                onChange={e => setTempVnt2ServerAddr(e.target.value)}
                                placeholder={$at("Enter Server Address")}
                              />
                            </div>
                            <div className="flex items-end gap-x-2">
                              <InputFieldWithLabel
                                size="SM"
                                type="password"
                                label={$at("Network Password (Optional)")}
                                value={tempVnt2Password}
                                onChange={e => setTempVnt2Password(e.target.value)}
                                placeholder={$at("Enter Network Password")}
                              />
                            </div>
                          </div>
                        )}

                        <div className="flex items-center gap-x-2">
                          <Button
                            size="SM"
                            theme="primary"
                            text={$at("Start")}
                            onClick={handleStartVnt2}
                          />
                        </div>
                      </div>
                    )}
                  </div>
                </div>
              </GridCard>
            </AutoHeight>
          )}

          {activeTab === "cloudflared" && (
                <AutoHeight>
                  <GridCard>
                    <div className="p-4">
                      <div className="space-y-4">
                        {renderVpnToolManager("cloudflared", "Cloudflare")}
                        {cloudflaredRunningStatus.running ? (
                          <div className="flex items-center gap-x-2">
                            <Button
                              size="SM"
                              theme="danger"
                              text={$at("Stop")}
                              onClick={handleStopCloudflared}
                            />
                            <Button
                              size="SM"
                              theme="light"
                              text={$at("Log")}
                              onClick={handleGetCloudflaredLog}
                            />
                          </div>
                        ) : (
                          <>
                            <div className="flex items-end gap-x-2">
                              <InputFieldWithLabel
                                size="SM"
                                type="text"
                                label={$at("Cloudflare Tunnel Token")}
                                value={cloudflaredToken}
                                onChange={e => setCloudflaredToken(e.target.value)}
                                placeholder={$at("Enter Cloudflare Tunnel Token")}
                              />
                          </div>
                            <div className="flex items-center gap-x-2">
                              <Button
                                size="SM"
                                theme="primary"
                                text={$at("Start")}
                                onClick={handleStartCloudflared}
                              />
                            </div>
                          </>
                        )}
                      </div>
                    </div>
                  </GridCard>
                </AutoHeight>
          )}

          {activeTab === "frp" && (
                <AutoHeight>
                  <GridCard>
                    <div className="p-4">
                      <div className="space-y-4">
                        {renderVpnToolManager("frpc", "frpc")}
                        <ConfigTemplateField
                          label={$at("Edit frpc.toml")}
                          template={FRPC_TOML_TEMPLATE}
                          value={frpcToml || ""}
                          rows={10}
                          readOnly={frpcRunningStatus.running}
                          onChange={setFrpcToml}
                        />
                        <div className="flex items-center gap-x-2">
                          {frpcRunningStatus.running ? (
                            <div className="flex items-center gap-x-2">
                              <Button
                                size="SM"
                                theme="danger"
                                text={$at("Stop")}
                                onClick={handleStopFrpc}
                              />
                              <Button
                                size="SM"
                                theme="light"
                                text={$at("Log")}
                                onClick={handleGetFrpcLog}
                              />
                            </div>
                          ) : (
                            <Button
                              size="SM"
                              theme="primary"
                              text={$at("Start")}
                              onClick={handleStartFrpc}
                            />
                          )}
                        </div>
                      </div>
                    </div>
                  </GridCard>
                </AutoHeight>
			)}

          {activeTab === "nps" && (
            <AutoHeight>
              <GridCard>
                <div className="p-4">
                  <div className="space-y-4">
                    {renderVpnToolManager("npc", "npc")}
                    <TextAreaWithLabel
                      label={$at("npc launch arguments")}
                      placeholder={$at("e.g. -launch=\"npc://client_id@server:8024/ws?type=auto&subprotocol=binary\"")}
                      value={npcArgs || ""}
                      rows={3}
                      readOnly={npcRunningStatus.running}
                      onChange={e => setNpcArgs(e.target.value)}
                    />
                    <div className="flex items-center gap-x-2">
                      {npcRunningStatus.running ? (
                        <div className="flex items-center gap-x-2">
                          <Button
                            size="SM"
                            theme="danger"
                            text={$at("Stop")}
                            onClick={handleStopNpc}
                          />
                          <Button
                            size="SM"
                            theme="light"
                            text={$at("Log")}
                            onClick={handleGetNpcLog}
                          />
                        </div>
                      ) : (
                        <Button
                          size="SM"
                          theme="primary"
                          text={$at("Start")}
                          onClick={handleStartNpc}
                        />
                      )}
                    </div>
                  </div>
                </div>
              </GridCard>
            </AutoHeight>
          )}

			{activeTab === "netbird" && (
				<AutoHeight>
					<GridCard>
						<div className="p-4">
							<div className="space-y-4">
								{renderVpnToolManager("netbird", "Netbird")}

								{/* Loading indicator */}
								{netbirdBusy && (
									<div className="flex items-center text-[rgba(22,152,217,1)] dark:text-[rgba(45,106,229,1)]">
										<LoadingSpinner className="h-4 w-4" />
									</div>
								)}

								<div className={netbirdBusy ? "pointer-events-none opacity-50" : ""}>
									{/* Not running state */}
									{netbirdAutoStartPending && !netbirdStatus.running && (
										<div className="space-y-4">{renderNetbirdManagementServer(false)}</div>
									)}

									{!netbirdAutoStartPending && !netbirdStatus.running && (
										<div className="flex items-center gap-x-2">
											<Button
												size="SM"
												theme="primary"
												text={$at("Start")}
												onClick={handleStartNetbird}
												disabled={netbirdStarting}
											/>
										</div>
									)}

									{/* Down state - needs login */}
									{netbirdStatus.running && netbirdStatus.state === "down" && (
										<div className="space-y-4">
											{renderNetbirdManagementServer(true)}
											<div className="flex items-center gap-x-2">
												<Button
													size="SM"
													theme="primary"
													text={netbirdPolling ? $at("Connecting...") : $at("Up")}
													onClick={handleNetbirdUp}
													disabled={netbirdPolling}
												/>
												<Button
													size="SM"
													theme="danger"
													text={$at("Stop")}
													onClick={handleStopNetbird}
												/>
											</div>
										</div>
									)}

									{netbirdStatus.running && netbirdStatus.state === "starting" && (
										<div className="space-y-4">
											{renderNetbirdManagementServer(false)}
											<div className="flex items-center gap-x-2">
												<Button
													size="SM"
													theme="danger"
													text={$at("Stop")}
													onClick={handleStopNetbird}
												/>
											</div>
										</div>
									)}

								{/* Disconnected state - after netbird down or service start */}
								{netbirdStatus.running && netbirdStatus.state === "disconnected" && (
									<div className="space-y-4">
										{renderNetbirdManagementServer(true)}
										<div className="flex items-center gap-x-2">
											<Button
												size="SM"
												theme="primary"
												text={netbirdPolling ? $at("Connecting...") : $at("Up")}
												onClick={handleNetbirdUp}
												disabled={netbirdPolling}
											/>
											<Button
												size="SM"
												theme="danger"
												text={$at("Stop")}
												onClick={handleStopNetbird}
											/>
										</div>
									</div>
								)}

								{/* Needs auth state - waiting for SSO */}
								{netbirdStatus.running && netbirdStatus.state === "needs_auth" && (
									<div className="space-y-4">
										{renderNetbirdManagementServer(false)}
										{netbirdStatus.ssoLoginUrl && (
											<div className="space-y-2 rounded-md border border-slate-200/60 p-3 dark:border-slate-700/60">
												<div className="text-sm font-medium text-slate-700 dark:text-slate-200">
													{$at("Binding Link")}
												</div>
												<div className="flex items-start gap-2">
													<a
														href={netbirdStatus.ssoLoginUrl}
														target="_blank"
														rel="noopener noreferrer"
														className="min-w-0 flex-1 break-all text-sm text-blue-600 dark:text-blue-400"
													>
														{netbirdStatus.ssoLoginUrl}
													</a>
													<Button
														size="SM"
														theme="light"
														text={$at("Copy")}
														onClick={() => handleCopyNetbirdLink(netbirdStatus.ssoLoginUrl)}
													/>
												</div>
											</div>
										)}
										<div className="flex items-center gap-x-2">
											<Button
												size="SM"
												theme="danger"
												text={$at("Down")}
												onClick={handleNetbirdDown}
											/>
											<Button
												size="SM"
												theme="light"
												text={$at("Status")}
												onClick={handleGetNetbirdStatusText}
											/>
										</div>
									</div>
								)}

								{/* Connected no port state */}
								{netbirdStatus.running && netbirdStatus.state === "connected_no_port" && (
									<div className="space-y-4">
										{renderNetbirdManagementServer(false)}
										<div className="flex items-center gap-x-2">
											<InputFieldWithLabel
												size="SM"
												label="IP"
												value={netbirdStatus.ip || ""}
												disabled={true}
												placeholder="NetBird IP"
											/>
										</div>
										<div className="flex items-center gap-x-2">
											<Button
												size="SM"
												theme="danger"
												text={$at("Down")}
												onClick={handleNetbirdDown}
											/>
											<Button
												size="SM"
												theme="light"
												text={$at("Status")}
												onClick={handleGetNetbirdStatusText}
											/>
										</div>
									</div>
								)}

								{/* Fully connected state */}
								{netbirdStatus.running && netbirdStatus.state === "connected" && (
									<div className="space-y-4">
										{renderNetbirdManagementServer(false)}
										<div className="flex items-center gap-x-2">
											<InputFieldWithLabel
												size="SM"
												label="IP"
												value={netbirdStatus.ip || ""}
												disabled={true}
												placeholder="NetBird IP"
											/>
										</div>
										<div className="flex items-center gap-x-2">
											<Button
												size="SM"
												theme="danger"
												text={$at("Down")}
												onClick={handleNetbirdDown}
											/>
											<Button
												size="SM"
												theme="light"
												text={$at("Status")}
												onClick={handleGetNetbirdStatusText}
											/>
										</div>
									</div>
								)}

									{/* Unknown state */}
									{netbirdStatus.running && netbirdStatus.state === "unknown" && (
										<div className="space-y-4">
											<div className="text-sm text-yellow-600 dark:text-yellow-400">
												Unknown status, please try again
											</div>
											{netbirdStatus.unknownReason && (
												<div className="space-y-2 rounded-md border border-yellow-300/60 bg-yellow-50/60 p-3 dark:border-yellow-700/60 dark:bg-yellow-950/20">
													<div className="text-sm font-medium text-slate-700 dark:text-slate-200">
														Current Match Condition
													</div>
													<pre className="whitespace-pre-wrap break-all text-xs text-slate-600 dark:text-slate-300">
														{netbirdStatus.unknownReason}
													</pre>
												</div>
											)}
											{netbirdStatus.statusOutput && (
												<div className="space-y-2 rounded-md border border-slate-200/60 p-3 dark:border-slate-700/60">
													<div className="text-sm font-medium text-slate-700 dark:text-slate-200">
														Current netbird status Output
													</div>
													<pre className="max-h-56 overflow-auto whitespace-pre-wrap break-all rounded bg-slate-50 p-3 text-xs text-slate-700 dark:bg-slate-900 dark:text-slate-200">
														{netbirdStatus.statusOutput}
													</pre>
												</div>
											)}
											<div className="flex items-center gap-x-2">
												<Button
													size="SM"
													theme="primary"
													text={$at("Refresh")}
													onClick={() => getNetbirdStatus()}
												/>
												<Button
													size="SM"
													theme="danger"
													text={$at("Stop")}
													onClick={handleStopNetbird}
												/>
											</div>
										</div>
									)}
								</div>
							</div>
						</div>
					</GridCard>
				</AutoHeight>
			)}
		</div>

      <LogDialog
        open={showCloudflaredLogModal}
        onClose={() => {
          setShowCloudflaredLogModal(false);
        }}
        title="Cloudflare Log"
        description={cloudflaredLog}
      />

      <LogDialog
        open={showEasyTierLogModal}
        onClose={() => {
          setShowEasyTierLogModal(false);
        }}
        title="EasyTier Log"
        description={easyTierLog}
      />
      
      <LogDialog
        open={showEasyTierNodeInfoModal}
        onClose={() => {
          setShowEasyTierNodeInfoModal(false);
        }}
        title="EasyTier Node Info"
        description={easyTierNodeInfo}
      />
        
      <LogDialog
        open={showWireguardLogModal}
        onClose={() => {
          setShowWireguardLogModal(false);
        }}
        title="WireGuard Log"
        description={wireguardLog}
      />

      <LogDialog
        open={showWireguardInfoModal}
        onClose={() => {
          setShowWireguardInfoModal(false);
        }}
        title="WireGuard Status"
        description={wireguardInfo}
      />

      <LogDialog
        open={showFrpcLogModal}
        onClose={() => {
          setShowFrpcLogModal(false);
        }}
        title="Frpc Log"
        description={frpcLog}
      />

      <LogDialog
        open={showNpcLogModal}
        onClose={() => {
          setShowNpcLogModal(false);
        }}
        title="Npc Log"
        description={npcLog}
      />

      <LogDialog
        open={showVntLogModal}
        onClose={() => {
          setShowVntLogModal(false);
        }}
        title="Vnt Log"
        description={vntLog}
      />
      
      <LogDialog
        open={showVntInfoModal}
        onClose={() => {
          setShowVntInfoModal(false);
        }}
        title="Vnt Info"
        description={vntInfo}
		/>

		<LogDialog
			open={showVnt2LogModal}
			onClose={() => {
				setShowVnt2LogModal(false);
			}}
			title="Vnt2 Log"
			description={vnt2Log}
		/>

		<LogDialog
			open={showVnt2InfoModal}
			onClose={() => {
				setShowVnt2InfoModal(false);
			}}
			title="Vnt2 Info"
			description={vnt2Info}
		/>

		<LogDialog
			open={showNetbirdStatusModal}
			onClose={() => {
				setShowNetbirdStatusModal(false);
			}}
			title="Netbird Status"
			description={netbirdStatusText}
		/>


    </div>
    </div>
  );
}

SettingsAccessIndex.loader = loader;
