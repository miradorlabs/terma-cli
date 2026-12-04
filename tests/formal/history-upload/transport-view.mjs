export const title = "History upload transport, pacing, and 429 gate";

const wSummary = (v) => {
  const counts = {};
  for (const pc of Object.values(v.pc)) {
    counts[pc] = (counts[pc] || 0) + 1;
  }
  return Object.entries(counts)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([k, n]) => `${n} ${k}`)
    .join(", ");
};

export const state = (v) => {
  const gated = v.now < v.trueGateUntil ? `gated->${v.trueGateUntil}` : "open";
  const pol = v.policy === "v2" ? (v.policyChangedDuring429 ? "pol=v2(429)" : "pol=v2") : "pol=v1";
  const ep = v.gateEpoch > 0 ? ` ep=${v.gateEpoch}` : "";
  const cxl = v.routeCancelled ? " cxl" : "";
  const bad = [];
  if (v.badPostWhileGated) bad.push("gated");
  if (v.badPostStaleCheck) bad.push("stale");
  if (v.badPostAfterPolicy429) bad.push("policy429");
  if (v.badPacingBurst) bad.push("burst");
  if (v.badBeforeAttemptWhileGated) bad.push("earlyPre");
  const badTag = bad.length > 0 ? ` BAD(${bad.join(",")})` : "";
  return `t=${v.now} ${gated} ${pol}${ep}${cxl}${badTag} | ${wSummary(v)}`;
};

const labels = {
  EnterTop: "worker enters send loop",
  GateSleepWake: "worker wakes from 429 gate sleep",
  RunBeforeAttempt: "worker runs BeforeAttempt",
  CredentialDone: "worker finishes credential lookup",
  ReserveSlot: "worker reserves pace slot",
  ReleaseGatedSlot: "worker releases gated slot and retries",
  PaceSleepWake: "worker wakes from pace sleep",
  AdmitOrRetryPost: "worker admits POST past gate check",
  PostResp200: "server answers 200 OK",
  PostResp429: "server returns 429",
  ThrottleSleepWake: "worker finishes 429 sleep and calls passed",
  PropagateRouteStop: "sessionQueue cancels project workers",
  CancelActiveWorker: "worker exits on ctx cancel",
  PolicyChange: "project policy changes to v2",
  ExternalCancel: "caller cancels ctx",
  Tick: "clock advances 1 tick",
  Terminated: "all workers finished",
};

const countPC = (v, name) => Object.values(v.pc).filter((p) => p === name).length;

export const step = (action, from, to) => {
  const base = action.replace(/W$/, "");
  if (base === "AdmitOrRetryPost" && from && to) {
    if (countPC(to, "top") > countPC(from, "top")) return "gate check requires retry";
    if (countPC(to, "cancelled") > countPC(from, "cancelled")) return "worker cancels before POST";
    return "worker admits POST past gate check";
  }
  if (base === "PostResp429" && from && to) {
    if (countPC(to, "stopping_budget") > countPC(from, "stopping_budget")) {
      return "server returns 429 (budget exhausted)";
    }
    return "server returns 429 and worker waits to retry";
  }
  return labels[action] ?? labels[base] ?? action;
};

export const group = (v) => {
  if (v.routeCancelled) return "cancelled";
  if (v.now < v.trueGateUntil) return "throttled";
  return "active";
};

export const colors = { active: "blue", throttled: "orange", cancelled: "tan" };
