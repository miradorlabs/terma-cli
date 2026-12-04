export const title = "Live relay account-switch fencing and hold queues";

const stageOf = (v) => {
  const pcs = Object.values(v.wPC);
  const heldCount = Object.keys(v.held || {}).length;
  const pinnedCount = Object.keys(v.pinnedHold || {}).length;
  const outCount = Array.isArray(v.outbox) ? v.outbox.length : 0;
  if (v.badCrossAccountSend) return "Cross-account send leak";
  if (v.badStaleGenBind) return "Stale generation bound";
  if (v.badUnpairedActivation) return "Unpaired sign-in activated";
  if (v.badPreLaneAdmit) return "Pre-lane telemetry admitted";
  if (v.badStaleHoldRelease) return "Stale hold released";
  if (v.sendPC === "have_token" || outCount > 0) return "Queued for fenced upload";
  if (v.deliverOwner === "sweep_pinned" || v.deliverOwner === "sweep_held" || pinnedCount > 0 || heldCount > 0) {
    return "Held awaiting attribution or policy";
  }
  if (pcs.includes("binding") || pcs.includes("ready_route") || pcs.includes("post_arrival") || pcs.includes("arrival")) {
    return "Checking lane, cutoff, and route";
  }
  if (pcs.every((p) => p === "done")) return "Export finished";
  return "Waiting for export";
};

export const state = (v) => {
  const disk =
    v.diskGlitch
      ? "Sign-in unreadable"
      : v.diskCredAcc === "none"
        ? "Signed out"
        : v.diskCredAcc !== v.diskCfgAcc
          ? "Two-file switch in progress"
          : `Signed in as ${v.diskCredAcc}`;
  return `${disk} — ${stageOf(v)}`;
};

const labels = {
  SwitchAccountAtomic: "user switches account",
  SwitchTwoFileStep1: "credentials file switches first",
  SwitchTwoFileStep2: "config file finishes pairing",
  StartGlitch: "sign-in read glitches",
  EndGlitch: "sign-in becomes readable",
  Tick: "hold timer advances",
  StartExport: "agent sends telemetry export",
  ArrivalObserve: "relay reads active sign-in",
  DecodeAndCutoff: "relay checks cutoff and staleness",
  RouteJudge: "relay judges session route",
  RouteBind: "relay confirms lane and binds",
  SweepHeldStart: "sweep inspects held part",
  SweepHeldBind: "sweep confirms lane for held part",
  SweepPinnedStart: "sweep inspects pinned hold",
  SweepPinnedBind: "sweep confirms lane for pinned hold",
  SenderFetchToken: "sender fetches account token",
  SenderFenceAndPost: "sender checks pre-send lane fence",
  Terminated: "quiescent",
};

export const step = (action) => labels[action] ?? labels[action.replace(/W$/, "")] ?? action;

export const group = (v) => {
  if (v.diskGlitch || v.diskCredAcc === "none" || v.diskCredAcc !== v.diskCfgAcc) return "switching";
  if (v.diskCredAcc === "B") return "accountB";
  return "accountA";
};

export const colors = { accountA: "blue", accountB: "teal", switching: "orange" };
