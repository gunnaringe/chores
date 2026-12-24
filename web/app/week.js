// The weekly summary: what a child did and earned, one week at a time. Every
// child's at the top of History (parents), and a child's own on their page.

import { call } from "./api.js";
import { isTicked, state } from "./state.js";
import { DOW, avatarHtml, dateStrOf, el, escapeHtml, formatAmount, formatDateStr, formatSignedAmount, isOptionalTask, mondayOfWeekStr, shiftDateStr, todayStr } from "./helpers.js";
import { render, rerenderPreservingFocus } from "./shell.js";

// The server keeps 62 days of occurrences, and a week it has started to
// delete would add up to too little.
const DAYS_KEPT = 61;

let weeksBack = 0; // which week is showing; 0 is this one

// Earlier weeks, loaded when first looked at: "family|monday" ->
// { occurrences, loadedWith }. loadedWith is the state.historyRecent of the
// time. Every load of the family's data replaces that array, so a different
// one means something may have changed since; the old figures then stay up
// until the new ones arrive.
const weeks = new Map();

export function resetWeekUiState() {
  weeksBack = 0;
}

function occurrencesOfWeek(monday) {
  if (weeksBack === 0) return state.historyRecent;
  const key = `${state.familyId}|${monday}`;
  const week = weeks.get(key) || { occurrences: null, loadedWith: null };
  if (week.loadedWith !== state.historyRecent) {
    week.loadedWith = state.historyRecent;
    weeks.set(key, week);
    call("ListTaskOccurrences", { familyId: state.familyId, startDate: monday, endDate: shiftDateStr(monday, 6) })
      .then((resp) => (week.occurrences = resp.occurrences || []))
      .catch((e) => (state.error = e.message || String(e)))
      .finally(() => {
        if (document.querySelector(".week-card")) rerenderPreservingFocus();
      });
  }
  return week.occurrences;
}

function isoWeekNumber(monday) {
  // The week belongs to the year its Thursday is in. UTC throughout, so no
  // clock change can shorten a day.
  const [y, m, d] = monday.split("-").map(Number);
  const thursday = Date.UTC(y, m - 1, d + 3);
  const newYear = Date.UTC(new Date(thursday).getUTCFullYear(), 0, 1);
  return Math.floor((thursday - newYear) / 864e5 / 7) + 1;
}

function dateRange(from, to) {
  const date = (s) => {
    const [y, m, d] = s.split("-").map(Number);
    return new Date(y, m - 1, d);
  };
  return new Intl.DateTimeFormat(localeTag(), { day: "numeric", month: "short" }).formatRange(date(from), date(to));
}

// How a day's must-dos went. Today's are "open" rather than missed until the
// day is over, and a chore that can't be ticked off any more was not missed.
function dayStatus(mustDos, date) {
  if (!mustDos.length) return "none";
  const done = mustDos.filter(isTicked).length;
  if (done === mustDos.length) return "done";
  if (date === todayStr()) return "open";
  return done ? "part" : "missed";
}
const DAY_ICONS = { done: "check", part: "remove", missed: "close", open: "", none: "" };

// own: on the child's own page, which already says who it is and what they
// are owed.
function renderChildWeek(summary, monday, occurrences, own) {
  const child = summary.child;
  const mine = occurrences.filter((o) => o.childId === child.id && (isTicked(o) || !o.closed));
  const mustDos = mine.filter((o) => !isOptionalTask(o));
  const extra = mine.filter((o) => isOptionalTask(o) && isTicked(o)).length;
  const sum = (entries) => ({ cents: entries.reduce((total, e) => total + Number((e.amount && e.amount.cents) || 0), 0) });
  const sunday = shiftDateStr(monday, 6);
  const thisWeek = (e) => {
    const day = dateStrOf(new Date(e.createdAt));
    return e.childId === child.id && day >= monday && day <= sunday;
  };
  const adjusted = sum(state.adjustments.filter(thisWeek));
  const paidOut = sum(state.payouts.filter(thisWeek));

  const facts = [];
  if (mustDos.length) facts.push(escapeHtml(t("week.mustDos", { done: mustDos.filter(isTicked).length, total: mustDos.length })));
  if (extra) facts.push(escapeHtml(t("week.extra", { n: extra })));
  if (adjusted.cents) facts.push(`${escapeHtml(t(adjusted.cents > 0 ? "week.bonus" : "week.deduction"))} ${formatSignedAmount(adjusted)}`);
  if (paidOut.cents) facts.push(`${escapeHtml(t("week.paidOut"))} ${formatAmount(paidOut)}`);
  // What's owed is a figure for now, so only this week's page has it.
  if (weeksBack === 0 && !own) facts.push(`${escapeHtml(t("week.owed"))} ${formatAmount(summary.balance)}`);

  const days = DOW().map((d, i) => {
    const date = shiftDateStr(monday, i);
    const status = dayStatus(mustDos.filter((o) => o.dueDate === date), date);
    const label = `${formatDateStr(date)}: ${t(`week.day.${status}`)}`;
    return `<div class="week-day" role="img" aria-label="${escapeHtml(label)}" title="${escapeHtml(label)}">
      <span>${escapeHtml(d.label)}</span><span class="week-dot ${status}"><span class="material-symbols-outlined">${DAY_ICONS[status]}</span></span>
    </div>`;
  });

  return el(`
    <div class="week-child">
      <div class="week-child-head">
        ${own ? "" : avatarHtml(child)}
        <div class="task-row-text">
          ${own ? "" : `<div class="task-title">${escapeHtml(child.name)}</div>`}
          <div class="task-meta">${facts.map((f) => `<span>${f}</span>`).join(" · ")}</div>
        </div>
        <div class="week-earned"><strong>${formatAmount(sum(mine.filter((o) => o.completedAt)))}</strong><div class="task-meta">${escapeHtml(t("week.earned"))}</div></div>
      </div>
      <div class="week-days">${days.join("")}</div>
    </div>
  `);
}

// Every child's week, or with childId just that child's, for their own page.
export function renderWeekCard(childId) {
  const summaries = childId ? state.summaries.filter((s) => s.child.id === childId) : state.summaries;
  if (!summaries.length) return null;
  const monday = shiftDateStr(mondayOfWeekStr(), -7 * weeksBack);
  const number = t("week.number", { n: isoWeekNumber(monday) });
  const heading = weeksBack === 0 ? t("week.this") : weeksBack === 1 ? t("week.last") : number;
  const range = dateRange(monday, shiftDateStr(monday, 6));
  const hasEarlier = shiftDateStr(monday, -7) >= shiftDateStr(todayStr(), -DAYS_KEPT);
  const arrow = (id, icon, label, enabled) =>
    `<button type="button" id="${id}" class="secondary btn-icon" title="${escapeHtml(label)}" aria-label="${escapeHtml(label)}" ${enabled ? "" : "disabled"}><span class="material-symbols-outlined">${icon}</span></button>`;
  const card = el(`
    <div class="card week-card">
      <div class="week-head">
        ${arrow("week-prev", "chevron_left", t("week.previous"), hasEarlier)}
        <div>
          <h2>${escapeHtml(heading)}</h2>
          <div class="task-meta">${escapeHtml(weeksBack < 2 ? `${number} · ${range}` : range)}</div>
        </div>
        ${arrow("week-next", "chevron_right", t("week.next"), weeksBack > 0)}
      </div>
    </div>
  `);
  const go = (step) => () => {
    weeksBack += step;
    render();
  };
  card.querySelector("#week-prev").addEventListener("click", go(1));
  card.querySelector("#week-next").addEventListener("click", go(-1));

  const occurrences = occurrencesOfWeek(monday);
  if (!occurrences) card.appendChild(el(`<p class="empty">${escapeHtml(t("history.loading"))}</p>`));
  else summaries.forEach((s) => card.appendChild(renderChildWeek(s, monday, occurrences, !!childId)));
  return card;
}
