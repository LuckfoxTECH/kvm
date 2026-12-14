package vpntool

import "kvm/internal/logging"

// VPN tool management runs behind the RPC layer and rewrites files under
// /userdata, so it keeps its own subsystem scope instead of borrowing the host
// logger.
var logger = logging.GetSubsystemLogger("vpntool")
