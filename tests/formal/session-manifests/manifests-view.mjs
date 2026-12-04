export const title = "Session manifests, .owner claims, delta fallback, retire, and parking";

const asArray = (v) => (Array.isArray(v) ? v : v ? Object.values(v) : []);

const conflicts = (a, b) => (a === "A" || a === "B") && (b === "A" || b === "B") && a !== b;

const sessionView = (v, k) => {
  const own = v.ownerFile?.[k] ?? "none";
  const mExists = Boolean(v.manifestExists?.[k]);
  const mAcc = v.manifestAccount?.[k] ?? "none";
  const mFiles = mExists ? asArray(v.manifestFiles?.[k]).sort() : [];
  const deltas = Object.keys(v.deltaExists || {})
    .filter((w) => v.deltaExists[w] && v.deltaSess?.[w] === k)
    .sort()
    .map((w) => ({
      acc: v.deltaAccount?.[w] ?? "none",
      files: asArray(v.deltaFiles?.[w]).sort(),
    }));
  const ownClaimed = own === "A" || own === "B";
  const admits = (acc) =>
    !(ownClaimed && conflicts(own, acc)) && (!mExists || !conflicts(mAcc, acc));
  const effFiles = new Set(mFiles);
  for (const d of deltas) {
    if (admits(d.acc)) {
      for (const f of d.files) effFiles.add(f);
    }
  }
  const ownLabel = own === "none" ? "unclaimed" : own === "empty" ? "owner=empty" : `owner=${own}`;
  const mLabel = mExists ? `manifest(${mAcc}: ${mFiles.join(",") || "empty"})` : "no manifest";
  const dLabel =
    deltas.length > 0
      ? ` + deltas(${deltas.map((d) => `${d.acc}:${d.files.join(",")}`).join(", ")})`
      : "";
  const mismatch =
    mExists && ownClaimed && (mAcc === "A" || mAcc === "B") && mAcc !== own;
  return { k, own, ownLabel, mLabel, dLabel, effFiles, mismatch, mExists, mAcc, deltas };
};

const hasLostTouched = (v, views) => {
  const byKey = Object.fromEntries(views.map((s) => [s.k, s]));
  for (const [k, okSet] of Object.entries(v.freshTouchedOk || {})) {
    const consumed = new Set(asArray(v.consumedFiles?.[k]));
    const mergedTo = v.mergedInto?.[k] ?? "none";
    const dstConsumed = mergedTo !== "none" ? new Set(asArray(v.consumedFiles?.[mergedTo])) : new Set();
    for (const f of asArray(okSet)) {
      if (consumed.has(f)) continue;
      if (byKey[k]?.effFiles.has(f)) continue;
      if (mergedTo !== "none" && (dstConsumed.has(f) || byKey[mergedTo]?.effFiles.has(f))) continue;
      return true;
    }
  }
  return false;
};

const hasLostParked = (v) => {
  const onDisk = new Set([
    ...asArray(v.parkedOpen),
    ...Object.values(v.parkedClosed || {}).flatMap((s) => asArray(s)),
  ]);
  const deliv = new Set(asArray(v.deliveredItems));
  for (const item of asArray(v.parkedOk)) {
    if (!deliv.has(item) && !onDisk.has(item)) return true;
  }
  return false;
};

const isTerminal = (p) => p === "done_ok" || p === "done_conflict" || p === "done_err";

export const state = (v) => {
  const keys = Object.keys(v.ownerFile || {}).sort();
  const views = keys.map((k) => sessionView(v, k));
  const sessText = views
    .map((s) => (keys.length === 1 ? `${s.ownLabel}, ${s.mLabel}${s.dLabel}` : `${s.k}: ${s.ownLabel}, ${s.mLabel}${s.dLabel}`))
    .join(" | ");

  const pcs = Object.values(v.pc || {});
  const allIdle = pcs.every((p) => p === "idle");
  const allDone = pcs.every(isTerminal);
  const conflictsCount = pcs.filter((p) => p === "done_conflict").length;
  const errCount = pcs.filter((p) => p === "done_err").length;
  const lockCount = Object.values(v.wInCrit || {}).filter(Boolean).length;

  const unlockedOps = Object.keys(v.pc || {})
    .filter((w) => {
      const p = v.pc[w];
      return (
        !v.wHeld?.[w] &&
        (p === "consume_write" ||
          p === "merge_write_into" ||
          p === "merge_remove_from" ||
          p === "park_write" ||
          p === "touch_unlocked_write_delta")
      );
    })
    .map((w) => v.op?.[w])
    .sort();

  const phase = allIdle
    ? "Start"
    : allDone
      ? errCount > 0
        ? "Finished (error)"
        : conflictsCount > 0
          ? "Finished (conflict rejected)"
          : "Finished"
      : lockCount > 1
        ? "Two lock holders"
        : unlockedOps.length > 0
          ? `Running (unlocked ${[...new Set(unlockedOps)].join("+")})`
          : lockCount === 1
            ? "Running (lock held)"
            : "Running";

  const dirText = !v.dirExists
    ? "store deleted"
    : v.lockInode === 0
      ? "lock unlinked"
      : "";

  const parked = [
    ...asArray(v.parkedOpen),
    ...Object.values(v.parkedClosed || {}).flatMap((s) => asArray(s)),
  ].sort();
  const parkText = parked.length > 0 ? `parked={${parked.join(",")}}` : "";

  const alarms = [];
  if (v.badOwnerOverwrite || v.badCrossAccountMerge || views.some((s) => s.mismatch)) {
    alarms.push("ACCOUNT ISOLATION BROKEN");
  }
  if (hasLostTouched(v, views)) alarms.push("TOUCHED FILE LOST");
  if (v.badParkRetireEnoent) alarms.push("PARK HIT ENOENT");
  if (v.badRetireClobber) alarms.push("RETIRE CLOBBERED LIVE WRITE");
  if (hasLostParked(v)) alarms.push("PARKED DATA LOST");

  const parts = [phase];
  if (dirText) parts.push(dirText);
  if (sessText && (keys.length > 1 || views[0].own !== "none" || views[0].mExists || views[0].deltas.length > 0)) {
    parts.push(sessText);
  }
  if (parkText) parts.push(parkText);
  if (alarms.length > 0) parts.push(alarms.join(" + "));
  return parts.join(" — ");
};

const labels = {
  StartOp: "hook starts",
  CreateMkdir: "ensure store directory exists",
  FlockOpen: "open store.lock",
  FlockAcquire: "acquire store.lock",
  FlockTimeout: "lock wait times out (!held)",
  CreateCheckMissing: "confirm store dir exists after timeout",
  ClaimReadOwner: "read .owner file",
  ClaimLoad: "load existing session for unclaimed .owner",
  ClaimLink: "claim .owner via hard-link",
  ClaimLinkOExclCreate: "O_EXCL fallback creates empty .owner",
  ClaimLinkOExclWrite: "O_EXCL fallback writes account to .owner",
  TouchCheckOwner: "check .owner account conflict",
  TouchUnlockedManifest: "check manifest.json account (!held)",
  TouchUnlockedWriteDelta: "write lockless .delta file",
  TouchAfterOwnerDone: "recheck afterOwner after .delta write",
  TouchLockedLoad: "load manifest and deltas under lock",
  TouchLockedWrite: "write manifest.json and clean up deltas",
  ConsumeLoad: "Consume loads manifest and deltas",
  ConsumeWrite: "Consume writes manifest.json",
  MergeLoadSrc: "Merge loads source session",
  MergeLoadDst: "Merge loads destination session",
  MergeAfterClaim: "Merge verifies claimed destination owner",
  MergeWriteInto: "Merge writes destination manifest.json",
  MergeRemoveFrom: "Merge deletes source manifest.json",
  PruneSnapshot: "Prune snapshots aged sessions",
  PruneDeleteManifest: "Prune removes aged manifest",
  PruneDeleteOwner: "Prune removes .owner (no deltas seen)",
  PruneOwners: "pruneOwners cleans aged lone .owner files",
  RetireCheckEmpty: "Retire checks store has only old store.lock",
  RetireUnlinkLock: "Retire unlinks store.lock",
  RetireUnlock: "Retire unlocks removed lock file",
  RetireRemoveDir: "Retire removes empty store dir",
  ParkWrite: "Park writes event",
  UnparkRead: "Unpark reads parked files",
  UnparkDeliverOk: "Unpark delivers and deletes read files",
  UnparkDeliverFail: "Unpark delivery fails (keeps files)",
  TakeRenameAndGlob: "Take renames open log and lists closed files",
  TakeStepOk: "Take imports one loss file",
  TakeStepFail: "Take import fails (stops cleanly)",
  Terminated: "all hooks finished",
};

export const step = (action, from, to) => {
  const base = action.replace(/W$/, "");
  if (base === "ParkWrite" && from && to) {
    if (!from.badParkRetireEnoent && to.badParkRetireEnoent) {
      return "unlocked Park fails with ENOENT (dir gone)";
    }
    const unlocked = Object.keys(from.pc || {}).some(
      (w) => from.pc[w] === "park_write" && to.pc?.[w] !== "park_write" && !from.wHeld?.[w]
    );
    return unlocked ? "unlocked Park writes delta .jsonl" : "locked Park appends to .jsonl";
  }
  if (base === "ConsumeWrite" && from && to) {
    const unlocked = Object.keys(from.pc || {}).some(
      (w) => from.pc[w] === "consume_write" && to.pc?.[w] !== "consume_write" && !from.wHeld?.[w]
    );
    return unlocked ? "unlocked Consume overwrites manifest.json" : "locked Consume writes manifest.json";
  }
  if (base === "MergeRemoveFrom" && from && to) {
    const unlocked = Object.keys(from.pc || {}).some(
      (w) => from.pc[w] === "merge_remove_from" && to.pc?.[w] !== "merge_remove_from" && !from.wHeld?.[w]
    );
    return unlocked ? "unlocked Merge deletes source manifest.json" : "locked Merge deletes source manifest.json";
  }
  return labels[action] ?? labels[base] ?? action;
};

export const group = (v) => {
  if (!v.dirExists) return "retired";
  const pcs = Object.values(v.pc || {});
  const allDone = pcs.every(isTerminal);
  if (allDone) {
    if (pcs.some((p) => p === "done_conflict")) return "conflict";
    return "done";
  }
  if (Object.values(v.deltaExists || {}).some(Boolean)) return "delta";
  return "active";
};

export const colors = {
  active: "blue",
  delta: "orange",
  done: "teal",
  conflict: "purple",
  retired: "tan",
};
