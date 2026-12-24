// The Today tab (parents, and the kiosk, which shows the same view) and a
// child's own checklist — both built from renderOccurrenceRow().

import { call } from "./api.js";
import { isParent, isTicked, loadFamilyData, state, tickOccurrence, tickOccurrences, withError } from "./state.js";
import { renderAdjustmentLine } from "./balance.js";
import { renderGoalCard, renderGoalProgress } from "./goal.js";
import { avatarHtml, el, escapeHtml, formatAmount, formatDateStr, formatSignedAmount, groupOccurrencesByClassification, isOptionalTask, taskIconHtml, todayStr } from "./helpers.js";
import { render, renderSwitcherChip } from "./shell.js";
import { renderWeekCard } from "./week.js";
import { setDashboardSelectedChildId } from "./dashboard.js";

// ---- Today tab (parents): today's status per child, at a glance -----------------------------------------------------

// One of today's occurrences, with its tap-to-complete tick. Shared by the
// parent's Today tab (and the kiosk, which renders the same view) and by a
// child's own screen — the two had drifted into duplicate copies of the same
// markup and the same complete/uncomplete handler.
//
// The description sits on its own line, clamped to two lines so a long one
// can't take over a card; tapping the text shows all of it. A done row is
// dimmed and struck through so what's left stands out at a glance.
//
// For a parent, a chore the children take in turn also gets a button to give
// today's turn to another of them.
function renderOccurrenceRow(occ) {
  const done = !!occ.completedAt;
  const waiting = !done && !!occ.claimedAt;
  // Tapping a waiting one approves it for a parent and takes the tick back
  // for a child or at the kiosk.
  const approving = waiting && !state.dashboardMode && isParent();
  const status = done ? "done" : waiting ? "waiting" : "todo";
  const action = approving ? t("today.approve") : done || waiting ? t("childTasks.markNotDone") : t("childTasks.markDone");
  const task = todaysTurnTask(occ);
  const swapping = !!task && status === "todo" && swapOpen === occ.taskId;
  const instead = task && task.swappedToChildId === occ.childId && state.users.find((u) => u.id === task.turnChildId);
  const row = el(`
    <div class="row occurrence-row${done ? " done" : ""}">
      <div class="task-row-main">
        ${taskIconHtml(occ)}
        <div class="task-row-text">
          <div class="task-title">${escapeHtml(occ.title)}</div>
          <div class="task-meta">${formatAmount(occ.amount)}${waiting ? ` · <span class="waiting-text">${escapeHtml(t("today.waiting"))}</span>` : ""}${instead ? ` · ${escapeHtml(t("today.insteadOf", { name: instead.name }))}` : ""}</div>
          ${occ.description ? `<div class="task-desc">${escapeHtml(occ.description)}</div>` : ""}
        </div>
      </div>
      ${task && status === "todo" ? `<button type="button" class="secondary btn-icon swap-btn" aria-expanded="${swapping}" title="${escapeHtml(t("today.swapTurn"))}" aria-label="${escapeHtml(t("today.swapTurn"))}"><span class="material-symbols-outlined">swap_horiz</span></button>` : ""}
      <button class="checkbtn ${status}" aria-pressed="${done || waiting}" title="${escapeHtml(action)}"><span class="material-symbols-outlined">${waiting && !approving ? "hourglass_top" : "check"}</span></button>
    </div>
  `);
  const desc = row.querySelector(".task-desc");
  if (desc) {
    row.querySelector(".task-row-text").addEventListener("click", () => desc.classList.toggle("expanded"));
  }
  row.querySelector(".checkbtn").addEventListener("click", () => tickOccurrence(occ, status === "todo" || approving));
  const swapBtn = row.querySelector(".swap-btn");
  if (swapBtn) {
    swapBtn.addEventListener("click", () => {
      swapOpen = swapping ? null : occ.taskId;
      render();
    });
  }
  if (swapping) row.appendChild(renderSwapPicker(occ, task));
  return row;
}

// The task whose turns a parent can swap from this row; undefined for any
// other row, and for children and the kiosk.
function todaysTurnTask(occ) {
  if (state.dashboardMode || !isParent() || occ.dueDate !== todayStr()) return undefined;
  return state.tasks.find((t_) => t_.id === occ.taskId && t_.turnChildId && t_.childIds.length > 1);
}

let swapOpen = null; // id of the task whose "who does it today?" is open

function renderSwapPicker(occ, task) {
  const picker = el(`<div class="swap-picker"><div class="section-label">${escapeHtml(t("today.swapHeading"))}</div><div class="chip-group"></div></div>`);
  task.childIds.forEach((id) => {
    const child = state.users.find((u) => u.id === id);
    if (!child) return;
    const current = id === occ.childId;
    const btn = el(`<button type="button" class="toggle-chip${current ? " active" : ""}" aria-pressed="${current}">${escapeHtml(child.name)}</button>`);
    btn.addEventListener("click", () => {
      swapOpen = null;
      if (current) return render();
      withError(async () => {
        await call("SwapTurn", { taskId: task.id, dueDate: occ.dueDate, childId: id });
        await loadFamilyData();
      });
    });
    picker.querySelector(".chip-group").appendChild(btn);
  });
  return picker;
}

// A cheer once a child's required chores for today are all ticked off —
// "all done" if nothing at all is left, "must-dos done" if optional ones
// still are. Null while anything required is open, and for a day where the
// only tasks are optional ones nobody has touched (nothing was required, so
// there's nothing to celebrate yet).
function allDoneBanner(occurrences) {
  const required = occurrences.filter((o) => !isOptionalTask(o));
  const allDone = occurrences.length && occurrences.every(isTicked);
  if (!allDone && !(required.length && required.every(isTicked))) return null;
  const text = allDone ? t("today.allDone") : t("today.mustDoDone");
  return el(`<div class="all-done-banner"><span class="material-symbols-outlined">celebration</span><span>${escapeHtml(text)}</span></div>`);
}

// Days in a row with every must-do done, from two: one day isn't a row yet.
// The server's count may be from before a tick that's still on its way, so
// today's part of it is worked out from the list on screen, and the number
// goes up as the last must-do is tapped.
function streakHtml(summary, todays) {
  const s = summary && summary.streak;
  if (!s) return ""; // not turned on for this family
  const required = todays.filter((o) => !isOptionalTask(o));
  const today = required.length > 0 && required.every(isTicked);
  const count = (s.days || 0) - (s.includesToday ? 1 : 0) + (today ? 1 : 0);
  if (count < 2) return "";
  const text = t("today.streak", { count: s.atLeast ? `${count}+` : count });
  return `<span class="streak"><span class="material-symbols-outlined">local_fire_department</span>${escapeHtml(text)}</span>`;
}

// Appends today's tasks under a "Must do" / "Can do" heading each, so what a
// child actually has to get done reads apart from what's optional extra —
// previously the two were one undifferentiated list and the distinction only
// existed as a pill in the parent's task editor.
function appendOccurrenceSections(container, occurrences) {
  const banner = allDoneBanner(occurrences);
  if (banner) container.appendChild(banner);
  groupOccurrencesByClassification(occurrences).forEach((group) => {
    container.appendChild(
      el(`<div class="section-label occurrence-group">${escapeHtml(group.label)}</div>`)
    );
    group.items.forEach((occ) => container.appendChild(renderOccurrenceRow(occ)));
  });
}

// Children whose "From yesterday" list is unfolded.
const catchUpOpen = new Set();

export function resetTodayUiState() {
  catchUpOpen.clear();
  swapOpen = null;
}

// Yesterday's chores nobody ticked off, for a chore done late in the evening
// or one that's fine to do a day late. Folded away: today's list is what the
// page is for, and what was simply skipped yesterday shouldn't crowd it. One
// day only, which is also as far back as the server lets a child or the
// kiosk go; parents reach further from History.
function appendCatchUp(container, childId) {
  const items = state.catchUp.filter((o) => o.childId === childId);
  if (!items.length) return;
  const left = items.filter((o) => !isTicked(o)).length;
  const open = catchUpOpen.has(childId);
  const toggle = el(`
    <button type="button" class="catch-up-toggle" aria-expanded="${open}">
      <span class="material-symbols-outlined">history</span>
      <span class="catch-up-label">${escapeHtml(t("today.fromYesterday"))}</span>
      <span class="catch-up-count">${escapeHtml(left ? t("today.catchUpLeft", { count: left }) : t("today.catchUpDone"))}</span>
      <span class="material-symbols-outlined">${open ? "expand_less" : "expand_more"}</span>
    </button>
  `);
  toggle.addEventListener("click", () => {
    if (open) catchUpOpen.delete(childId);
    else catchUpOpen.add(childId);
    render();
  });
  container.appendChild(toggle);
  if (open) items.forEach((occ) => container.appendChild(renderOccurrenceRow(occ)));
}

// One child's card: avatar + name (or, in the kiosk's single-child mode, a
// switcher chip in that exact spot — see opts.switchOptions), today's
// tasks, and the earned/owed stat strip. Extracted out of renderTodayTab so
// the kiosk dashboard's "one child at a time" mode can reuse this same card
// for whichever child is currently selected instead of duplicating it.
export function renderChildCard(s, opts) {
  opts = opts || {};
  const todays = state.occurrences.filter((o) => o.childId === s.child.id);
  const doneCount = todays.filter(isTicked).length;
  const metaText = todays.length ? t("today.progress", { done: doneCount, total: todays.length }) : t("childTasks.empty");

  const card = el(`<div class="card"></div>`);
  const headerRow = el(`<div class="row" style="padding-top:0;"><div class="task-row-main"></div></div>`);
  const mainRow = headerRow.querySelector(".task-row-main");

  if (opts.switchOptions && opts.switchOptions.length > 1) {
    mainRow.appendChild(
      renderSwitcherChip({
        id: "dashboard-child-switch",
        label: t("dashboard.switchChildLabel"),
        avatarUser: s.child,
        selectedValue: s.child.id,
        options: opts.switchOptions.map((c) => ({ value: c.id, label: c.name })),
        onChange: (value) => {
          setDashboardSelectedChildId(value);
          render();
        },
      })
    );
    mainRow.appendChild(el(`<div class="task-row-text"><div class="task-meta">${escapeHtml(metaText)}</div></div>`));
  } else {
    mainRow.appendChild(el(avatarHtml(s.child, "lg")));
    mainRow.appendChild(el(`
      <div class="task-row-text">
        <div class="task-title">${escapeHtml(s.child.name)}</div>
        <div class="task-meta">${escapeHtml(metaText)}</div>
      </div>
    `));
  }
  const streak = streakHtml(s, todays);
  if (streak) headerRow.appendChild(el(streak));
  card.appendChild(headerRow);

  if (!todays.length) {
    card.appendChild(el(`<p class="empty">${escapeHtml(t("childTasks.empty"))}</p>`));
  } else {
    appendOccurrenceSections(card, todays);
  }
  appendCatchUp(card, s.child.id);

  card.appendChild(el(`
    <div class="grid-2 stat-strip">
      <div class="stat"><div class="value">${formatAmount(s.earnedToday)}</div><div class="label">${escapeHtml(t("accounting.earnedToday"))}</div></div>
      <div class="stat"><div class="value">${formatAmount(s.balance)}</div><div class="label">${escapeHtml(t("accounting.balanceOwed"))}</div></div>
    </div>
  `));
  const goal = renderGoalProgress(s);
  if (goal) card.appendChild(goal);
  return card;
}

// Every tick waiting for the parent, from any day, so one from last week isn't
// forgotten once it has left the children's cards. Not on the kiosk, which
// can't approve and never loads the list.
function renderApprovals() {
  const waiting = state.awaiting.filter((o) => o.claimedAt);
  if (!waiting.length) return null;
  const card = el(`<div class="card approvals"><h2>${escapeHtml(t("today.approvalHeading"))}</h2></div>`);
  waiting.forEach((occ) => {
    const row = el(`
      <div class="row">
        <div class="task-row-main">
          ${taskIconHtml(occ)}
          <div class="task-row-text">
            <div class="task-title">${escapeHtml(occ.title)}</div>
            <div class="task-meta">${escapeHtml(occ.childName)} · ${escapeHtml(formatDateStr(occ.dueDate))} · ${formatAmount(occ.amount)}</div>
          </div>
        </div>
        <div class="actions">
          <button type="button" class="secondary" data-action="decline">${escapeHtml(t("today.decline"))}</button>
          <button type="button" data-action="approve">${escapeHtml(t("today.approve"))}</button>
        </div>
      </div>
    `);
    row.querySelector('[data-action="approve"]').addEventListener("click", () => tickOccurrence(occ, true));
    row.querySelector('[data-action="decline"]').addEventListener("click", () => tickOccurrence(occ, false));
    card.appendChild(row);
  });
  if (waiting.length > 1) {
    const all = el(`<button type="button" class="secondary approve-all">${escapeHtml(t("today.approveAll", { count: waiting.length }))}</button>`);
    // Exactly the ones listed here, not one that comes in meanwhile.
    all.addEventListener("click", () => tickOccurrences(waiting, true));
    card.appendChild(all);
  }
  return card;
}

// summaries defaults to state.summaries (the parent's own Today tab); the
// kiosk dashboard passes a filtered list instead, so the two never drift
// into separate copies of the same card markup.
export function renderTodayTab(summaries) {
  const list = summaries || state.summaries;
  const wrap = el(`<div></div>`);
  if (!list.length) {
    wrap.appendChild(el(`<div class="card"><p class="empty">${escapeHtml(t("accounting.noChildren"))}</p></div>`));
    return wrap;
  }

  const approvals = renderApprovals();
  if (approvals) wrap.appendChild(approvals);
  list.forEach((s) => wrap.appendChild(renderChildCard(s)));

  return wrap;
}

// ---- Tasks tab (children): today's checklist + earnings -----------------------------------------------------
//
// A child has nowhere else to go in the app — no separate balance or family
// page — so this single view carries both their checklist and the numbers
// (earned today, earned this week, current balance) that used to live on a
// dedicated Accounting tab.

export function renderChildTasksTab() {
  const wrap = el(`<div></div>`);
  const summary = state.summaries.find((s) => s.child.id === state.userId);
  if (summary) {
    wrap.appendChild(el(`
      <div class="card">
        <div class="grid-3 stat-strip" style="margin-top:0;">
          <div class="stat"><div class="value">${formatAmount(summary.earnedToday)}</div><div class="label">${escapeHtml(t("accounting.earnedToday"))}</div></div>
          <div class="stat"><div class="value">${formatAmount(summary.earnedThisWeek)}</div><div class="label">${escapeHtml(t("accounting.earnedThisWeek"))}</div></div>
          <div class="stat"><div class="value">${formatAmount(summary.balance)}</div><div class="label">${escapeHtml(t("accounting.balanceOwed"))}</div></div>
        </div>
      </div>
    `));
  }
  wrap.appendChild(renderChildOccurrences());
  if (summary) wrap.appendChild(renderGoalCard(summary));
  const week = renderWeekCard(state.userId);
  if (week) wrap.appendChild(week);
  const adjustments = renderChildAdjustments();
  if (adjustments) wrap.appendChild(adjustments);
  return wrap;
}

// The latest bonuses and deductions with the parent's reason, so a balance
// that moved without a chore explains itself. A few, not the whole list:
// this page is a checklist first.
const CHILD_ADJUSTMENTS_SHOWN = 5;
function renderChildAdjustments() {
  const mine = state.adjustments.filter((a) => a.childId === state.userId).slice(0, CHILD_ADJUSTMENTS_SHOWN);
  if (!mine.length) return null;
  const card = el(`<div class="card"><h2>${escapeHtml(t("accounting.adjustmentsHeading"))}</h2></div>`);
  mine.forEach((a) => card.appendChild(el(`<div class="row">${renderAdjustmentLine(a)}<strong>${formatSignedAmount(a.amount)}</strong></div>`)));
  return card;
}

function renderChildOccurrences() {
  const mine = state.occurrences.filter((o) => o.childId === state.userId);
  const summary = state.summaries.find((s) => s.child.id === state.userId);
  const card = el(`<div class="card"><div class="heading-row"><h2>${escapeHtml(t("childTasks.heading"))}</h2>${streakHtml(summary, mine)}</div></div>`);
  if (!mine.length) {
    card.appendChild(el(`<p class="empty">${escapeHtml(t("childTasks.empty"))}</p>`));
  } else {
    appendOccurrenceSections(card, mine);
  }
  appendCatchUp(card, state.userId);
  return card;
}
