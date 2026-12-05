export const title = "Project outbox sender, policy fence, and deselection";

const statusLabel = (st) => {
  if (st === "active") return "Project active";
  if (st === "blocked") return "Project blocked";
  if (st === "refused") return "Org access lost";
  if (st === "deselected") return "Project deselected";
  return st;
};

const pcLabel = (v) => {
  const qLen = Array.isArray(v.queue) ? v.queue.length : 0;
  if (v.badCrossAccountSend) return "Cross-account send leak";
  if (v.badSendAfterDeselectOrOrgLoss) return "Sent after deselect or org loss";
  if (v.badContentLeak) return "Unfiltered prompt leaked";
  if (qLen === 0) return "Outbox empty";
  if (v.pc === "top") return "Scanning outbox";
  if (v.pc === "nb_set_keyless") return "Marking sender blocked";
  if (v.pc === "resolve_policy" || v.pc === "filter_queued" || v.pc === "fetch_token") return "Preparing batch";
  if (v.pc === "pre_send_fence") return "Checking pre-send fence";
  if (v.pc === "http_do") return "Uploading batch";
  if (v.pc === "sleeping") {
    if (v.sSleepKind === "backoff") return "Backing off after error";
    if (v.sSleepKind === "keyless") return "Waiting for routing state";
    return "Idle";
  }
  return v.pc;
};

export const state = (v) => {
  const acc = v.activeAcc === "A" ? "" : ` (${v.activeAcc === "B" ? "account B" : "signed out"})`;
  const pol = v.includePrompts ? "" : " [prompts off]";
  return `${statusLabel(v.projStatus)}${acc}${pol} — ${pcLabel(v)}`;
};

const labels = {
  NextBatch: "sender scans outbox batch",
  NextBatchSetKeyless: "sender marks project waiting",
  ResolvePolicy: "sender resolves fresh policy",
  FilterQueued: "sender filters queued content",
  FetchToken: "sender fetches account token",
  PreSendFence: "sender checks pre-send fence",
  HTTP200Sent: "server accepts batch (200)",
  HTTP403OrgNotAccessible: "server returns 403 org access lost",
  HTTP401Refused: "server returns 401 token refused",
  HTTPSignInRetired: "server returns sign-in retired",
  WakeByStateChange: "OnStateChange wakes sender",
  WakeByPoke: "new entry wakes sender",
  WakeByTimer: "retry timer wakes sender",
  CommitPolicyNarrow: "policy refresh disables prompts",
  CommitStateReplaceNarrow: "routing state replaced with prompts off",
  CommitUnblockProject: "policy refresh unblocks project",
  CommitUnblockEntry: "entry becomes sendable",
  CommitOrgAccessLost: "org access loss commits",
  NudgeDismissWhenGone: "refresh nudge sees project gone",
  CommitDeselect: "user deselects project",
  DeliverOnStateChange: "relay notifies sender of change",
  SweepDropDeselected: "sweep drops deselected queue",
  EnqueueNewEntry: "new telemetry enqueued",
  AccountSwitchAway: "user switches to account B",
  AccountSwitchBack: "user switches back to account A",
  Terminated: "sender remains idle",
};

export const step = (action, from, to) => {
  if (action === "PreSendFence" && from && to) {
    if (to.pc === "http_do") return "pre-send fence admits upload";
    if (to.pc === "top") return "pre-send fence aborts on state change";
    return "pre-send fence defers batch";
  }
  return labels[action] ?? action;
};

export const group = (v) => {
  if (v.projStatus === "deselected" || v.projStatus === "refused") return "stopped";
  if (v.projStatus === "blocked" || v.activeAcc !== "A") return "waiting";
  return "active";
};

export const colors = { active: "blue", waiting: "orange", stopped: "tan" };
