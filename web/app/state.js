// The `state` object and the setters that persist parts of it, loading
// family data from the API, and the background auto-refresh.

import { call } from "./api.js";
import { applyTheme, dateStrOf, dayBeforeStr, deviceTimeZone, mondayOfWeekStr, setFamilyTimeZone, todayStr } from "./helpers.js";
import { render } from "./shell.js";
import { loadDashboardData } from "./dashboard.js";

// ---- state -----------------------------------------------------------

export const state = {
  familyId: localStorage.getItem("chores.familyId") || null,
  userId: localStorage.getItem("chores.userId") || null,
  tab: "home",
  families: [],
  users: [],
  tasks: [],
  occurrences: [],
  summaries: [],
  payouts: [],
  catchUp: [], // yesterday's chores still open, or ticked off today; see setLoadedOccurrences()
  awaiting: [], // ticks waiting for a parent's approval, any day; loaded for parents only
  adjustments: [], // bonuses (positive) and deductions (negative); a child gets only their own
  error: null,
  auth: null,
  membership: null, // { bound, memberships: [{ user, family }] }
  invitations: [],
  editingTaskId: null,
  addingTask: false, // whether the task editor sheet is open on a new task
  pushConfig: null, // { vapidPublicKey }
  historyRecent: [], // occurrences from this Monday through today; a child login gets only their own
  monthlyEarningsByChild: {}, // child id -> [{yearMonth, earned}], most recent first (Balance tab)
  historyLater: [], // accumulated older pages, oldest loaded last
  historyLaterOffset: 0,
  historyLaterHasMore: true,
  historyLaterLoaded: false,
  historySearchQuery: "",
  historySearchResults: null, // null = not searching; array once a search has run
  historySearchOffset: 0,
  historySearchHasMore: false,
  // Whether the History tab also shows occurrences that were due but never
  // completed. A device-level display preference (not per-family), so it's
  // persisted straight to localStorage rather than reset in
  // resetHistoryState() below.
  historyShowIncomplete: localStorage.getItem("chores.historyShowIncomplete") === "1",
  dashboardMode: false, // true when the page was loaded at /dashboard
  dashboardKey: null,
  dashboardConfig: null, // { enabled, dashboardKey } — this family's own kiosk config, shown in Settings
  dashboardScreen: "today", // "today" | "settings" — which screen the kiosk itself is showing; resets to "today" on every reload
  // This login's personal access tokens (see settings.apiTokensHeading) —
  // identity-scoped rather than family-scoped, so unlike dashboardConfig
  // this is NOT reset in setFamilyId when switching families.
  personalAccessTokens: null,
};

function resetHistoryState() {
  state.historyRecent = [];
  state.historyLater = [];
  state.historyLaterOffset = 0;
  state.historyLaterHasMore = true;
  state.historyLaterLoaded = false;
  state.historySearchQuery = "";
  state.historySearchResults = null;
  state.historySearchOffset = 0;
  state.historySearchHasMore = false;
}

export function setFamilyId(id) {
  if (id !== state.familyId) {
    resetHistoryState();
    state.dashboardConfig = null;
  }
  state.familyId = id;
  if (id) localStorage.setItem("chores.familyId", id);
  else localStorage.removeItem("chores.familyId");
}
export function setUserId(id) {
  state.userId = id;
  if (id) localStorage.setItem("chores.userId", id);
  else localStorage.removeItem("chores.userId");
}

// The parent identity this browser is anchored to for the current family —
// used to stop the user picker from ever offering "continue as" a *different*
// parent (no impersonating a co-parent), while still allowing switching to
// any child (the picker's actual intended use: previewing a kid's view, or
// marking a chore done on their behalf) and switching back to yourself.
// This is simply your bound identity — there's nothing to persist, since
// login already pins you to exactly one user per family.
export function getHomeUserId() {
  const m = state.membership && state.membership.memberships && state.membership.memberships.find((x) => x.family.id === state.familyId);
  return m && m.user.role === "USER_ROLE_PARENT" ? m.user.id : null;
}

export function currentUser() {
  return state.users.find((u) => u.id === state.userId) || null;
}
export function isParent() {
  const u = currentUser();
  return !!u && u.role === "USER_ROLE_PARENT";
}
export function roleLabel(role) {
  return role === "USER_ROLE_PARENT" ? t("role.parent") : t("role.child");
}

export async function withError(fn) {
  try {
    state.error = null;
    await fn();
  } catch (e) {
    state.error = e.message || String(e);
  }
  render();
}

// ---- ticks on their way to the server ----------------------------------
//
// Ticking a chore off shows at once instead of after two round trips. Until
// the server has confirmed it, any load that finishes in between (the
// auto-refresh, or the reload after another tick) may carry an answer from
// before the tick, so each load is followed by applyPendingTicks(), which
// puts the unconfirmed ones back on top. Otherwise ticking three chores
// quickly would make them flicker back.

const pendingTicks = new Map(); // tickKey -> { status, sent }
const tickKey = (o) => `${o.taskId}|${o.childId}|${o.dueDate}`;

// Whether a chore was ticked: done, or waiting for a parent's approval,
// which is as far as the child can take it.
export const isTicked = (o) => !!(o.completedAt || o.claimedAt);
const tickStatus = (o) => (o.completedAt ? "done" : o.claimedAt ? "waiting" : "todo");

// Whether the server treats this device's ticks as a parent's. That goes by
// the login, not by state.userId: a parent viewing the app as a child still
// completes chores outright.
function ticksAsParent() {
  if (state.dashboardMode) return false;
  const own = state.membership && state.membership.memberships && state.membership.memberships.find((m) => m.family.id === state.familyId);
  return !!own && own.user.role === "USER_ROLE_PARENT";
}

// Sets one occurrence to a status, and moves its amount in or out of the
// child's figures when it becomes or stops being done. Those go by the day a
// chore was due, so one from yesterday is never "earned today", and on a
// Monday not "this week" either. The timestamps only need to be truthy here;
// the reload that follows brings the real ones. The same occurrence can be in
// more than one list.
function setStatusLocally(key, status) {
  const copies = [...state.occurrences, ...state.catchUp, ...state.awaiting, ...state.historyRecent].filter((o) => tickKey(o) === key);
  if (!copies.length) return;
  const occ = copies[0];
  const paid = (status === "done" ? 1 : 0) - (occ.completedAt ? 1 : 0);
  const now = new Date().toISOString();
  for (const o of copies) {
    if (tickStatus(o) === status) continue;
    o.completedAt = status === "done" ? now : undefined;
    o.claimedAt = status === "waiting" ? now : undefined;
  }
  const summary = state.summaries.find((s) => s.child.id === occ.childId);
  if (!paid || !summary) return;
  const cents = Number((occ.amount && occ.amount.cents) || 0) * paid;
  const fields = ["balance"];
  if (occ.dueDate === loadedDay) fields.push("earnedToday");
  if (occ.dueDate >= mondayOfWeekStr()) fields.push("earnedThisWeek");
  for (const field of fields) {
    summary[field] = { cents: Number((summary[field] && summary[field].cents) || 0) + cents };
  }
}

function applyPendingTicks() {
  for (const [key, tick] of pendingTicks) setStatusLocally(key, tick.status);
}

export const tickOccurrence = (occ, done) => tickOccurrences([occ], done);

// Several at once share one reload. One that fails is taken back without
// holding up the others.
export function tickOccurrences(occs, done) {
  const ticks = occs.map((occ) => {
    const key = tickKey(occ);
    const before = tickStatus(occ);
    const status = !done ? "todo" : occ.needsApproval && !ticksAsParent() ? "waiting" : "done";
    const previous = pendingTicks.get(key);
    const tick = { status };
    // A tick and an untick of the same chore must reach the server in the
    // order they were tapped, so the second waits for the first.
    tick.sent = (previous ? previous.sent.catch(() => {}) : Promise.resolve()).then(() =>
      call(done ? "CompleteTask" : "UncompleteTask", { taskId: occ.taskId, childId: occ.childId, dueDate: occ.dueDate })
    );
    pendingTicks.set(key, tick);
    setStatusLocally(key, status);
    return { key, before, tick };
  });
  render();
  return withError(async () => {
    const forget = ({ key, tick }) => {
      if (pendingTicks.get(key) === tick) pendingTicks.delete(key);
    };
    const results = await Promise.allSettled(ticks.map(({ tick }) => tick.sent));
    const failed = results.find((r) => r.status === "rejected");
    const sent = ticks.filter((t_, i) => {
      if (results[i].status === "fulfilled") return true;
      // A newer tap on the same chore owns what's shown now.
      if (pendingTicks.get(t_.key) === t_.tick) setStatusLocally(t_.key, t_.before);
      forget(t_);
      return false;
    });
    // Forgotten only after a load that started once the server had them: see
    // above for what an older load would otherwise show.
    try {
      if (sent.length) await loadFamilyData();
    } finally {
      sent.forEach(forget);
    }
    if (failed) throw failed.reason;
  });
}

// ---- data loading ------------------------------------------------------

// The day the occurrences on screen were loaded for; see dayRolloverTick().
let loadedDay = "";

// Takes a load of yesterday and today. Of yesterday it keeps what can still
// be caught up on, plus what was ticked off today, so a chore stays where it
// was tapped and a wrong tap can be undone until midnight.
export function setLoadedOccurrences(day, occurrences) {
  // A holiday theme may start or end with the new day.
  if (day !== loadedDay) applyTheme();
  loadedDay = day;
  // A chore deleted today is still listed for today, but can't be ticked.
  state.occurrences = occurrences.filter((o) => o.dueDate === day && (o.completedAt || !o.closed));
  state.catchUp = occurrences.filter(
    (o) => o.dueDate !== day && !o.closed && (!o.completedAt || dateStrOf(new Date(o.completedAt)) === day)
  );
  applyPendingTicks();
}

export async function loadAuth() {
  const res = await fetch("/auth/me");
  state.auth = await res.json();
}

export async function loadMembership() {
  state.membership = await call("GetMyMembership", {});
}

export function selectMembership(m) {
  state.families = [m.family];
  setFamilyId(m.family.id);
  setUserId(m.user.id);
}

export async function loadFamilyData() {
  if (state.dashboardMode) return loadDashboardData();
  if (!state.familyId) return;
  const [usersResp, tasksResp, summariesResp, payoutsResp, adjustmentsResp] = await Promise.all([
    call("ListUsers", { familyId: state.familyId }),
    call("ListTasks", { familyId: state.familyId }),
    call("ListChildSummaries", { familyId: state.familyId }),
    call("ListPayouts", { familyId: state.familyId }),
    call("ListAdjustments", { familyId: state.familyId }),
  ]);
  state.users = usersResp.users || [];
  state.tasks = tasksResp.tasks || [];
  // The new summaries go in together with the occurrences below: they count
  // the same ticks, and applyPendingTicks() corrects the two as a pair.
  state.payouts = payoutsResp.payouts || [];
  state.adjustments = adjustmentsResp.adjustments || [];
  setFamilyTimeZone(summariesResp.timeZone);

  if (state.userId && !state.users.find((u) => u.id === state.userId)) {
    setUserId(null);
  }
  if (!summariesResp.timeZone && isParent()) await adoptDeviceTimeZone();

  const day = todayStr();
  // The week so far is for History's recent groups and the weekly summary, at
  // most seven days of occurrences. The rest of History is loaded on demand,
  // only while that tab is open.
  const [occResp, weekResp, awaitingResp] = await Promise.all([
    call("ListTaskOccurrences", { familyId: state.familyId, startDate: dayBeforeStr(day), endDate: day }),
    call("ListTaskOccurrences", { familyId: state.familyId, startDate: mondayOfWeekStr(), endDate: day }),
    isParent() ? call("ListTaskOccurrences", { familyId: state.familyId, awaitingApproval: true }) : {},
  ]);
  state.summaries = summariesResp.summaries || [];
  state.awaiting = awaitingResp.occurrences || [];
  state.historyRecent = weekResp.occurrences || [];
  setLoadedOccurrences(day, occResp.occurrences || []);

  // Parent-only RPC — a bound child hitting it gets PermissionDenied, and
  // invitations aren't shown anywhere in the child view anyway.
  if (isParent()) {
    const invResp = await call("ListInvitations", { familyId: state.familyId });
    state.invitations = invResp.invitations || [];
  }

  // Balance's per-child month-by-month earnings. Parent-only, like History
  // above — a child has no Balance tab to show it on.
  if (isParent()) {
    const monthlyEntries = await Promise.all(
      state.summaries.map((s) => call("ListMonthlyEarnings", { childId: s.child.id }).then((r) => [s.child.id, r.months || []]))
    );
    state.monthlyEarningsByChild = Object.fromEntries(monthlyEntries);
  }
}

// A family created before it had a time zone has none, and the server then
// counts its days in UTC. The first parent to open the app gives it theirs,
// once per session per family: they can change it in Settings, and a
// failure (a zone the server doesn't know) must not break loading.
const timeZoneAdoptionTried = new Set();
async function adoptDeviceTimeZone() {
  const tz = deviceTimeZone();
  if (!tz || timeZoneAdoptionTried.has(state.familyId)) return;
  timeZoneAdoptionTried.add(state.familyId);
  try {
    await call("UpdateFamily", { familyId: state.familyId, timeZone: tz });
  } catch {
    return;
  }
  setFamilyTimeZoneLocally(tz);
}

// Records a family time zone change on the client: the family objects the
// Settings card reads, and the date todayStr() reports.
export function setFamilyTimeZoneLocally(tz) {
  patchFamilyLocally({ timeZone: tz });
  setFamilyTimeZone(tz);
}

// loadFamilyData() doesn't touch state.families or state.membership, so a
// changed family field has to be put into both, or Settings and the topbar
// would show the old one until the next full membership reload.
export function patchFamilyLocally(fields) {
  const fam = state.families.find((f) => f.id === state.familyId);
  if (fam) Object.assign(fam, fields);
  const membership = state.membership && state.membership.memberships && state.membership.memberships.find((m) => m.family.id === state.familyId);
  if (membership) Object.assign(membership.family, fields);
}

export async function loadPushConfig() {
  state.pushConfig = await call("GetPushConfig", {});
}

// ---- Auto-refresh -----------------------------------------------------
// Always on — a background refresh every few minutes keeps task status up
// to date if someone else marks something done while you're looking at
// this page. Not user-configurable: there's no real downside to it, and it
// already pauses itself below whenever it would actually get in the way.

export const AUTO_REFRESH_MS = 5 * 60 * 1000;

// A background refresh rebuilds the whole DOM via render(), which would
// wipe out anything the user is mid-typing into a form. Skipping the tick
// while a text/number/select field has focus avoids that at the cost of
// simply trying again next tick.
function isEditingSomething() {
  const active = document.activeElement;
  if (!active) return false;
  return active.tagName === "INPUT" || active.tagName === "TEXTAREA" || active.tagName === "SELECT";
}

let lastAutoRefreshAt = Date.now();

async function autoRefreshTick() {
  if (!state.familyId || !state.userId) return;
  if (document.hidden || isEditingSomething()) return;
  lastAutoRefreshAt = Date.now();
  await withError(loadFamilyData);
}

setInterval(autoRefreshTick, AUTO_REFRESH_MS);

// Load the new day's chores as it begins, rather than leaving yesterday's
// list up (and tappable) until the next refresh. A check on the clock every
// half minute, not one timer set for midnight: a sleeping phone or tablet
// suspends timers, and the family's midnight isn't necessarily the
// device's. One attempt per day; if it fails, the ordinary refresh retries.
const DAY_CHECK_MS = 30 * 1000;
let rolloverTriedFor = "";
async function dayRolloverTick() {
  const today = todayStr();
  if (!loadedDay || today === loadedDay || today === rolloverTriedFor) return;
  if (document.hidden || isEditingSomething()) return;
  rolloverTriedFor = today;
  await withError(loadFamilyData);
}
setInterval(dayRolloverTick, DAY_CHECK_MS);
// Also catch up immediately when the tab regains focus after being hidden
// long enough that a tick would otherwise have fired while backgrounded
// (browsers throttle/suspend timers in hidden tabs).
document.addEventListener("visibilitychange", () => {
  if (document.hidden) return;
  if (Date.now() - lastAutoRefreshAt >= AUTO_REFRESH_MS) autoRefreshTick();
  else dayRolloverTick();
});
