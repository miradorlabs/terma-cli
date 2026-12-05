export const title = "Hook spool routed flush, concurrent append, and revalidation";

const seqLen = (s) => (s && typeof s === "object" ? Object.keys(s).length : 0);

const phaseLabel = {
  init: "Idle",
  have_account: "Preparing batch",
  loop_top: "Preparing batch",
  read_batch: "Preparing batch",
  admit_batch: "Preparing batch",
  fetch_key: "Fetching token",
  send_parcels: "Sending parcels",
  collect_outcomes: "Acknowledging spool",
  ack_lock: "Acknowledging spool",
  ack_write: "Acknowledging spool",
  done: "Flush done",
};

export const state = (v) => {
  const phase = phaseLabel[v.fPC] ?? v.fPC;
  const auth = v.authAccount === "A" ? "auth=A" : `auth=${v.authAccount}`;
  const route = v.diskRoute.account === "A"
    ? (v.diskRoute.enr?.eA2 === "active" ? "route=A" : `route=A(eA2:${v.diskRoute.enr?.eA2})`)
    : `route=${v.diskRoute.account}`;
  const qTag = v.fPC === "done" ? (seqLen(v.spoolFile) > 0 ? " queued" : " empty") : "";
  const bad = [];
  if (v.badCrossAccount) bad.push("cross-account");
  if (v.badStaleSignIn) bad.push("stale-signin");
  const badTag = bad.length > 0 ? ` BAD(${bad.join(",")})` : "";
  return `${phase} | ${auth} ${route}${qTag}${badTag}`;
};

const labels = {
  FlushReadAccount: "start flush for active account",
  FlushAcquireDeliveryLock: "acquire delivery lock",
  ReadBatchAcquireLock: "acquire flush lock to read",
  ReadBatchAndRelease: "read spool batch",
  AdmitBatch: "admit batch into parcels",
  FetchUserKey: "fetch user token once",
  DeferAllOnHeadroom: "defer parcels on headroom",
  RevalidateParcel: "revalidate routing before POST",
  ParcelSendOK: "parcel POST succeeds (200 OK)",
  ParcelSendFail: "parcel POST fails (requeue)",
  SendParcelsFinish: "all parcel workers finish",
  CollectOutcomes: "collect partial delivery outcomes",
  AckAcquireLock: "acquire flush lock to ack",
  AckWriteAndRelease: "ack batch and requeue unsent",
  AppendAcquireLock: "hook acquires flush lock",
  AppendWriteAndRelease: "hook appends event",
  EnvSwitchSignIn: "sign-in switches to Account B",
  EnvSwitchRoutingState: "routing state switches to Account B",
  EnvDeselectEA2: "project eA2 deselected mid-flush",
  EnvBlockEA2: "project eA2 blocked mid-flush",
  EnvExternalResetSpool: "spool truncated externally",
  Terminated: "flush finished",
};

export const step = (action) => labels[action] ?? labels[action.replace(/Step$/, "")] ?? action;

export const group = (v) => {
  if (v.badCrossAccount || v.badStaleSignIn) return "violation";
  if (v.fPC === "done") return "done";
  if (v.authAccount !== "A" || v.diskRoute.account !== "A") return "switched";
  return "flushing";
};

export const colors = {
  flushing: "blue",
  switched: "orange",
  done: "teal",
  violation: "pink",
};
