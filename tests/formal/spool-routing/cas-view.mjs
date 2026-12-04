export const title = "Multi-writer routing state CAS (setup vs daemon refresh vs consent)";

const diskSummary = (diskStatus, disk) => {
  if (diskStatus !== "ok") return diskStatus;
  const vals = Object.values(disk.projects ?? {});
  if (vals.length === 0) return `${disk.account}:[]`;
  const names = vals.map((p) => p.proj).join(",");
  return `${disk.account}:[${names}]`;
};

const setupLabel = (v) => {
  if (v.setupPC === "init") return "setup=idle";
  if (v.setupPC === "baseline_ready" || v.setupPC === "loaded_existing") return "setup=active";
  return v.setupResult === "ok" ? "setup=committed" : "setup=rejected";
};

export const state = (v) => {
  const lane = v.liveLane !== "A" ? ` lane=${v.liveLane}` : "";
  const bad = [];
  if (v.badAccountClobber) bad.push("account-clobber");
  if (v.badLostConsent) bad.push("consent-clobber");
  if (v.badStaleEpochWrite) bad.push("stale-epoch");
  const badTag = bad.length > 0 ? ` BAD(${bad.join(",")})` : "";
  return `${diskSummary(v.diskStatus, v.disk)}${lane} | ${setupLabel(v)}${badTag}`;
};

const labels = {
  SetupLoadBaseline: "setup loads baseline",
  SetupLoopRead: "setup reads disk in retry loop",
  SetupTryCommit: "setup attempts CAS commit",
  DaemonSnapshot: "daemon starts project refresh",
  DaemonCommitPolicy: "daemon commits refreshed policy",
  DaemonCommitFailure: "daemon records refresh failure",
  DaemonCommitOrgAccessLost: "daemon marks org access lost",
  PeerConsentDeselect: "concurrent writer deselects project",
  PeerConsentSelectP2: "concurrent writer selects project p2",
  PeerSwitchSignIn: "sign-in switches to Account B",
  PeerSwitchBackToA: "sign-in switches back to Account A",
  PeerAccountBReplace: "Account B replaces routing state",
  PeerTeardown: "teardown deletes routing state",
  Terminated: "all writers finished",
};

export const step = (action, from, to) => {
  const base = action.replace(/Step$/, "");
  if (base === "SetupTryCommit" && from && to) {
    if (to.setupPC === "baseline_ready") return "setup CAS hits stale generation and retries";
    if (to.setupResult === "err") return "setup CAS rejects stale or mismatched state";
    if (to.badLostConsent && !from.badLostConsent) return "setup Replace overwrites concurrent consent change";
    if (to.badAccountClobber && !from.badAccountClobber) return "setup clobbers other account state";
    return "setup commits routing state";
  }
  return labels[action] ?? labels[base] ?? action;
};

export const group = (v) => {
  if (v.badAccountClobber || v.badLostConsent || v.badStaleEpochWrite) return "violation";
  if (v.setupPC === "done" && v.daemonPC !== "fetched") return "done";
  if (v.peerConsentDone) return "consent_changed";
  return "active";
};

export const colors = {
  active: "blue",
  consent_changed: "orange",
  done: "teal",
  violation: "pink",
};
