// Example configuration snippets used as placeholders / "insert template"
// shortcuts for the file-based modes of every managed tunnel tool.
//
// Sources:
//   frpc      https://github.com/fatedier/frp (conf/frpc.toml, conf/frpc_full_example.toml)
//   wireguard https://www.wireguard.com/quickstart/ (wg-quick format)
//   vnt       vnt-dev/vnt v1.x common/src/config/file_config.rs (YAML, despite the .ini name)
//   vnt2      vnt2_cli --conf-example (TOML)
//   easytier  https://github.com/orgs/EasyTier/discussions/1965 (TOML)
//
// Only a safe subset of each schema is shown: enough to start the client,
// with every optional block commented out.

export const FRPC_TOML_TEMPLATE = `# frpc configuration (TOML, frp v0.52+)
serverAddr = "1.2.3.4"
serverPort = 7000

# Must match auth.token in frps.toml
auth.method = "token"
auth.token = "your_token"

log.to = "./frpc.log"
log.level = "info"

# One [[proxies]] block per exposed service.
# localIP/localPort is the address frpc talks to on this device.
[[proxies]]
name = "pikvm-web"
type = "tcp"
localIP = "127.0.0.1"
localPort = 80
remotePort = 6000
`;

export const WIREGUARD_CONF_TEMPLATE = `# wg0.conf, wg-quick format
# On the peer that acts as the server, Address is usually 10.0.0.1/24
# and the [Peer] section lists the client public key instead.
[Interface]
PrivateKey = <this_device_private_key>
Address = 10.0.0.2/24
# Optional: DNS = 10.0.0.1
# Optional: MTU = 1420
ListenPort = 51820

[Peer]
PublicKey = <peer_public_key>
# AllowedIPs = 10.0.0.0/24 (only the tunnel) or 0.0.0.0/0, ::/0 (all traffic)
AllowedIPs = 10.0.0.0/24
Endpoint = vpn.example.com:51820
# Keeps the NAT mapping alive; harmless on the server side
PersistentKeepalive = 25
`;

export const VNT_INI_TEMPLATE = `# vnt-cli v1 configuration file.
# The content is YAML, the .ini suffix is historical.
# token is required, every other key falls back to its default.

# Network token issued by the server (required)
token: "your_network_token"

# Server address, udp:// tcp:// ws:// wss:// are accepted
server_address: "udp://1.2.3.4:29872"

# Device name shown to other peers
name: "pikvm"

# Stable device id, keep it unchanged across restarts
device_id: "kvm-01"

# Encryption password (optional, must match the other peers)
# password: "your_password"

# Compression: none / lz4 (optional)
# compressor: "lz4"

# Transport used to reach the server: all / udp / tcp / ws / wss
use_channel: "all"

# Skip server certificate verification (optional)
# finger: false
`;

export const VNT2_TOML_TEMPLATE = `# vnt2_cli configuration file (TOML)
# Same keys as the Parameters mode of this page.

# Network id, nodes with the same value form one LAN (required)
network_code = "your_network_code"

# Server list, quic:// tcp:// wss:// dynamic:// are accepted (required)
server = ["tcp://1.2.3.4:29872"]

# Device name and stable device id (optional)
# device_name = "pikvm"
# device_id = "kvm-01"

# Encryption password (optional, must match the other nodes)
# password = "your_password"

# Fixed virtual address, a plain IP is treated as /24 (optional, needed when
# no server or several servers are configured)
# ip = "10.26.0.2/24"

# Server certificate check: skip (default) / standard / finger:<sha256>
# Required for self-signed servers, e.g. cert_mode = "skip"
cert_mode = "skip"

# The local control service port is set by the Control Port field in this
# page, so ctrl_port is deliberately left out here: a value in this file would
# be overridden by the page.

# Subnets this node exposes to / accepts from the virtual network (optional)
# output = ["192.168.1.0/24"]
# input = ["192.168.1.0/24"]
`;

export const EASYTIER_TOML_TEMPLATE = `# EasyTier configuration file (TOML)
# Passed to "easytier-core -c <file>". When -c is used every CLI flag is
# ignored, so everything the client needs must be configured here.

instance_name = "default"   # Identifies this VPN node on the same machine
hostname = "pikvm"          # Host name of this device

# Network identity (required)
[network_identity]
network_name = "my-network"     # Same name + secret joins the same network
network_secret = "my-secret"    # Shared secret, may be left empty

# Virtual address: either ipv4 or dhcp
ipv4 = "10.144.0.1"
dhcp = false

# Listener addresses advertised to other peers
listeners = [
  "tcp://0.0.0.0:11010",
  "udp://0.0.0.0:11010",
]

# At least one reachable peer is needed to join an existing network
[[peer]]
uri = "tcp://public.easytier.cn:11010"

# RPC portal for easytier-cli / easytier-web
rpc_portal = "0.0.0.0:15888"
rpc_portal_whitelist = ["127.0.0.1/32", "::1/128"]

# Export a LAN behind this node (optional)
# [[proxy_network]]
# cidr = "192.168.1.0/24"
# allow = ["tcp", "udp", "icmp"]

# Use another node as the internet exit (optional)
# exit_nodes = ["10.144.0.2"]

[flags]
default_protocol = "udp"
dev_name = "easytier0"
mtu = 1380
enable_encryption = true
enable_ipv6 = false
no_tun = false
latency_first = false
`;
