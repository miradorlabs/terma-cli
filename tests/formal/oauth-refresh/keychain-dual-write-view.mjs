export const title = "Keychain and user-credentials.json dual-write consistency";

const storeSummary = (v) => {
  if (!v.filePresent) {
    return v.kcPresent ? "Signed out (orphan keychain item)" : "Signed out";
  }
  if (v.fileInFile) {
    return v.fileStaleKC ? "File-backed (stale keychain item)" : "File-backed";
  }
  if (!v.kcPresent) return "Keychain-indexed (tokens missing -> fail closed)";
  if (v.kcSession !== "none" && v.kcSession !== v.fileSession) {
    return "Keychain-indexed (session mismatch -> fail closed)";
  }
  return "Keychain-backed";
};

const unlockedPhase = (v) => {
  const pcs = Object.values(v.wPC);
  if (pcs.includes("delete_forget")) return " | pending unlocked forget()";
  if (pcs.includes("reloc_rollback")) return " | pending unlocked relocate rollback";
  if (pcs.includes("after_save")) {
    const anyFailUnindexed = Object.keys(v.wPC).some(
      (k) => v.wPC[k] === "after_save" && v.wSaveErr[k] && v.wUnindexed[k],
    );
    if (anyFailUnindexed) return " | pending unlocked afterSave rollback";
  }
  if (pcs.includes("save_write_file") || pcs.includes("update_write_file") || pcs.includes("reloc_write_file")) {
    return " | writing file (locked)";
  }
  return "";
};

export const state = (v) => {
  const bad = [];
  if (v.badUnlockedDelete) bad.push("unlocked-kc-delete");
  if (v.badGenMonotonic) bad.push("gen-not-monotonic");
  if (v.badCrossSessDelete) bad.push("cross-session-delete");
  if (v.badUnreadReplace) bad.push("unread-replace");
  const badTag = bad.length > 0 ? ` BAD(${bad.join(",")})` : "";
  return `${storeSummary(v)}${unlockedPhase(v)}${badTag}`;
};

const labels = {
  SaveBegin: "write new sign-in to keychain (locked)",
  CommitFileWrite: "commit file and release lock",
  FailFileWrite: "file write fails and releases lock",
  CrashBeforeFileWrite: "crash before atomic file rename",
  UpdateBegin: "rotate tokens (locked)",
  AfterSaveRun: "run post-unlock afterSave",
  DeleteFileStep: "DeleteCredential removes file entry and releases lock",
  DeleteForgetStep: "DeleteCredential runs unlocked forget(secret.Delete)",
  DeleteOrSignOutIf: "run locked DeleteIf / SignOutIf",
  RelocateBegin: "Relocate copies tokens to target store (locked)",
  RelocateRollbackStep: "Relocate runs unlocked rollback secret.Delete",
  RelocateSweepStep: "Relocate sweeps stale keychain item",
  LateKeychainLand: "timed-out keychain write lands late",
  ToggleInsecureMode: "toggle InsecureStorage mode",
  Terminated: "all operations finished",
};

export const step = (action, from, to) => {
  const base = action.replace(/^Do/, "");
  if (base === "AfterSaveRun" && from && to) {
    if (to.badUnlockedDelete && !from.badUnlockedDelete) {
      return "unlocked afterSave deletes concurrent session's keychain item";
    }
    return "post-unlock afterSave finishes";
  }
  if (base === "DeleteForgetStep" && from && to) {
    if (to.badUnlockedDelete && !from.badUnlockedDelete) {
      return "unlocked forget() deletes concurrent session's keychain item";
    }
    return "unlocked forget() clears old keychain item";
  }
  if (base === "RelocateRollbackStep" && from && to) {
    if (to.badUnlockedDelete && !from.badUnlockedDelete) {
      return "unlocked relocate rollback deletes concurrent session's keychain item";
    }
    return "unlocked relocate rollback clears keychain copy";
  }
  return labels[action] ?? labels[base] ?? action;
};

export const group = (v) => {
  if (v.badUnlockedDelete || v.badGenMonotonic || v.badCrossSessDelete || v.badUnreadReplace) {
    return "violation";
  }
  if (!v.filePresent) return "signed_out";
  if (!v.fileInFile && (!v.kcPresent || (v.kcSession !== "none" && v.kcSession !== v.fileSession))) {
    return "fail_closed";
  }
  return "consistent";
};

export const colors = {
  consistent: "blue",
  signed_out: "tan",
  fail_closed: "orange",
  violation: "pink",
};
