export const title = "OAuth refresh token rotation and in-doubt tracking";

const phaseOf = (pc) => {
  if (pc === "idle" || pc === "wait_refreshing" || pc === "wait_flock") return "waiting";
  if (pc === "in_tx_load" || pc === "redeem_entry" || pc === "loop_mark") return "checking";
  if (pc === "post_token") return "calling server";
  if (pc === "sleeping") return "backoff";
  if (pc === "deadlocked_retire") return "deadlocked";
  return pc;
};

export const state = (v) => {
  const store = !v.storePresent
    ? "signed out"
    : `${v.storeSession} tok=${v.storeTok}${v.storeExpired ? " exp" : " fresh"}${v.storeRetired ? " retired" : ""}${v.storeInDoubtSince >= 0 ? " in-doubt" : v.storeInDoubtSince === -1 ? " spent" : ""}`;
  const srv = `srv=${v.srvStatus}(R${v.srvActiveTok})`;
  const unsaved = Object.values(v.cUnsaved).some((s) => Array.isArray(s) && s.length > 0)
    ? " unsaved-in-RAM"
    : "";
  const bad = [];
  if (v.badCrossSessionDelete) bad.push("cross-session-del");
  if (v.badFalseSignOut) bad.push("false-sign-out");
  if (v.badStaleTokenReplay) bad.push("stale-replay");
  if (v.badPostPastGrace) bad.push("past-grace");
  if (v.badRetiredAccepted) bad.push("retired-accepted");
  const badTag = bad.length > 0 ? ` BAD(${bad.join(",")})` : "";

  const pcs = Object.values(v.wPC).map(phaseOf);
  const doneCount = pcs.filter((p) => p === "done" || p === "crashed").length;
  const total = pcs.length;
  const active = pcs.find((p) => p !== "waiting" && p !== "done" && p !== "crashed") ?? (doneCount === total ? "all done" : "waiting");
  return `${store} | ${srv}${unsaved} | ${active} (${doneCount}/${total} done)${badTag}`;
};

const labels = {
  StartRefresh: "client starts refresh",
  StartRefreshRefused: "client retries refused token",
  AcquireRefreshing: "client acquires in-process refresh lock",
  AcquireFileLock: "process acquires credential file lock",
  TxLoadAndCheck: "process loads stored credential",
  RedeemEntry: "process checks expiry, retirement, and grace",
  LoopPastGrace: "in-doubt refresh past grace ends sign-in",
  LoopMark: "process connects and marks refresh in-doubt on disk",
  PostNotConnected: "dial fails before connecting (nothing marked)",
  PostHeldBackPastGrace: "sendGuard holds back past-grace POST",
  PostHeldBack: "sendGuard holds back past-grace POST",
  PostRotated: "server rotates refresh token (200 OK)",
  PostSuperseded: "server returns 409 REFRESH_SUPERSEDED",
  PostInDoubt: "server 5xx or lost reply leaves refresh in doubt",
  PostUnspent: "429 or bare 401 after connecting (unspent)",
  PostRetired: "server answers SIGN_IN_RETIRED",
  PostOver: "server rejects refresh token (401)",
  WakeSleep: "retry backoff sleep completes",
  StandaloneDeleteIf: "stale DeleteCredentialIf runs",
  ExternalRelogin: "user signs in as new session s2",
  ExternalRetire: "peer marks session retired on disk",
  ServerRetire: "server retires session s1",
  ExternalServerRevoke: "server revokes session",
  WorkerCrash: "process crashes mid-refresh",
  Tick: "clock advances",
  Terminated: "all refreshes finished",
};

export const step = (action, from, to) => {
  const base = action.replace(/^Do/, "");
  if (base === "PostRotated" && from && to) {
    const hadUnsaved = Object.values(from.cUnsaved).some((s) => Array.isArray(s) && s.length > 0);
    const hasUnsaved = Object.values(to.cUnsaved).some((s) => Array.isArray(s) && s.length > 0);
    if (!hadUnsaved && hasUnsaved) {
      return "server rotates R1->R2, save to disk fails (R2 only in RAM)";
    }
    return "server rotates token and saves to disk";
  }
  if (base === "PostSuperseded" && from && to) {
    if (from.storePresent && !to.storePresent) {
      return "409 REFRESH_SUPERSEDED (second or past grace) wipes stored sign-in";
    }
    if (from.fileLock !== "none" && to.fileLock === "none") {
      if (to.wResult?.[from.fileLock] === "ok") {
        return "409 REFRESH_SUPERSEDED adopts winner's stored pair";
      }
      return "409 REFRESH_SUPERSEDED (second or past grace) ends sign-in";
    }
    return "first 409 REFRESH_SUPERSEDED schedules retry";
  }
  if (base === "PostUnspent" && from && to) {
    if (to.storeInDoubtSince >= 0 && from.storeInDoubtSince >= 0 && to.diskFailsLeft < from.diskFailsLeft) {
      return "unspent answer; settle fails to clear in-doubt mark";
    }
  }
  if (base === "RedeemEntry" && from && to) {
    if (to.badRetiredAccepted && !from.badRetiredAccepted) {
      return "redeem sees non-expired token and returns nil before checking RetiredAt";
    }
    if (from.storePresent && !to.storePresent) {
      return "in-doubt mark past grace wipes stored sign-in";
    }
  }
  return labels[action] ?? labels[base] ?? action;
};

export const group = (v) => {
  if (v.badCrossSessionDelete || v.badFalseSignOut || v.badStaleTokenReplay || v.badPostPastGrace || v.badRetiredAccepted) {
    return "violation";
  }
  if (!v.storePresent) return "signed_out";
  if (v.storeSession === "s2") return "relogged_in";
  if (v.storeRetired || v.srvStatus === "retired") return "retired";
  return "active";
};

export const colors = {
  active: "blue",
  relogged_in: "teal",
  retired: "orange",
  signed_out: "tan",
  violation: "pink",
};
