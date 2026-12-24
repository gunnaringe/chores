// The Balance tab (parents): balances, payouts, bonuses and deductions, and
// each child's monthly earnings breakdown.

import { call } from "./api.js";
import { loadFamilyData, state, withError } from "./state.js";
import { avatarHtml, el, escapeHtml, formatAmount, formatMonthName, formatSignedAmount, labelWithCurrencyUnit } from "./helpers.js";
import { render } from "./shell.js";

// ---- Accounting tab -----------------------------------------------------

// Which child's month-by-month earnings breakdown is showing, if any —
// transient UI state like expandedFamilyRow in family.js: module-level rather than
// in `state`, reset on navigation by resetTransientUiState(). Only one
// child's table is open at a time, the same restriction expandedFamilyRow
// puts on the family list.
let expandedMonthlyChildId = null;
// Which entry of a balance history is showing its inline "undo?" confirm,
// the same two-step pattern History uses for un-ticking a chore.
let confirmingUndoId = null;
// The open "bonus or deduction" form, if any: { childId, kind, amount, note }.
// Kept here rather than read from the fields when submitting, so a refused
// attempt (every one of which re-renders the page) doesn't empty the form.
let adjustmentDraft = null;

export function resetBalanceUiState() {
  expandedMonthlyChildId = null;
  confirmingUndoId = null;
  adjustmentDraft = null;
}

function entryLine(createdAt, label, pillClass, note) {
  return `<span>${new Date(createdAt).toLocaleDateString(localeTag())} <span class="pill ${pillClass}">${escapeHtml(label)}</span> ${note ? "— " + escapeHtml(note) : ""}</span>`;
}

// The date, kind and reason of a bonus or deduction. Also used by the
// child's own page (today.js).
export function renderAdjustmentLine(a) {
  const bonus = Number(a.amount.cents) > 0;
  return entryLine(a.createdAt, t(bonus ? "accounting.bonus" : "accounting.deduction"), bonus ? "optional" : "", a.note);
}

// Everything besides chores that moved a child's balance, newest first:
// payouts, bonuses and deductions.
function balanceHistory(childId) {
  const payouts = state.payouts
    .filter((p) => p.childId === childId)
    .map((p) => ({
      id: p.id,
      createdAt: p.createdAt,
      line: entryLine(p.createdAt, p.fullPayout ? t("accounting.full") : t("accounting.partial"), "", p.note),
      amount: { cents: -Number(p.amount.cents) },
      undoLabel: t("accounting.undoPayout"),
      confirmLabel: t("accounting.confirmUndoPayout"),
      undo: () => call("DeletePayout", { payoutId: p.id }),
    }));
  const adjustments = state.adjustments
    .filter((a) => a.childId === childId)
    .map((a) => ({
      id: a.id,
      createdAt: a.createdAt,
      line: renderAdjustmentLine(a),
      amount: a.amount,
      undoLabel: t("accounting.undoAdjustment"),
      confirmLabel: t("accounting.confirmUndoAdjustment"),
      undo: () => call("DeleteAdjustment", { adjustmentId: a.id }),
    }));
  return [...payouts, ...adjustments].sort((a, b) => new Date(b.createdAt) - new Date(a.createdAt));
}

// One entry in the log, with an undo for one recorded by mistake (500 typed
// for 50, the wrong child): deleting it puts the balance back.
function renderHistoryEntry(entry) {
  const confirming = confirmingUndoId === entry.id;
  const row = el(`
    <div class="row">
      ${entry.line}
      <div class="actions" style="align-items:center;">
        <strong style="white-space:nowrap;">${formatSignedAmount(entry.amount)}</strong>
        ${
          confirming
            ? `<button class="danger" data-action="confirm-undo">${escapeHtml(entry.confirmLabel)}</button>
               <button type="button" class="secondary" data-action="cancel-undo">${escapeHtml(t("taskList.cancel"))}</button>`
            : `<button type="button" class="secondary btn-icon" data-action="undo" title="${escapeHtml(entry.undoLabel)}" aria-label="${escapeHtml(entry.undoLabel)}"><span class="material-symbols-outlined">undo</span></button>`
        }
      </div>
    </div>
  `);
  const on = (action, handler) => {
    const btn = row.querySelector(`[data-action="${action}"]`);
    if (btn) btn.addEventListener("click", handler);
  };
  on("undo", () => {
    confirmingUndoId = entry.id;
    render();
  });
  on("confirm-undo", () =>
    withError(async () => {
      confirmingUndoId = null;
      await entry.undo();
      await loadFamilyData();
    })
  );
  on("cancel-undo", () => {
    confirmingUndoId = null;
    render();
  });
  return row;
}

// Adding a bonus or making a deduction. Folded away behind its heading:
// it's needed now and then, and the payout form above it every week.
function renderAdjustmentCard(childId, balanceCents) {
  const draft = adjustmentDraft && adjustmentDraft.childId === childId ? adjustmentDraft : null;
  const card = el(`
    <div class="card">
      <div class="row expandable">
        <span>${escapeHtml(t("accounting.adjustHeading"))}</span>
        <span class="material-symbols-outlined chevron">${draft ? "expand_less" : "expand_more"}</span>
      </div>
    </div>
  `);
  card.querySelector(".expandable").addEventListener("click", () => {
    adjustmentDraft = draft ? null : { childId, kind: "bonus", amount: "", note: "" };
    render();
  });
  if (!draft) return card;

  const deducting = draft.kind === "deduction";
  const form = el(`
    <div class="row-detail">
      <p class="hint" style="margin:10px 0;">${escapeHtml(t("accounting.adjustHint"))}</p>
      <div class="segmented" role="group" aria-label="${escapeHtml(t("accounting.adjustHeading"))}">
        <button type="button" data-kind="bonus" class="${deducting ? "" : "active"}" aria-pressed="${!deducting}">${escapeHtml(t("accounting.bonus"))}</button>
        <button type="button" data-kind="deduction" class="${deducting ? "active" : ""}" aria-pressed="${deducting}">${escapeHtml(t("accounting.deduction"))}</button>
      </div>
      <div class="field" style="margin-top:14px;">
        <label for="adjust-amount">${escapeHtml(labelWithCurrencyUnit(t("accounting.amountLabel")))}</label>
        <input type="number" min="0.01" step="0.5" inputmode="decimal" class="input-full" id="adjust-amount" value="${escapeHtml(draft.amount)}" />
      </div>
      <div class="field">
        <label for="adjust-note">${escapeHtml(t(deducting ? "accounting.reason" : "accounting.reasonOptional"))}</label>
        <input type="text" class="input-full" id="adjust-note" />
      </div>
      <div class="actions stack" style="margin-top:16px;">
        <button data-action="adjust" class="${deducting ? "danger" : ""}">${escapeHtml(t(deducting ? "accounting.deduct" : "accounting.addBonus"))}</button>
      </div>
    </div>
  `);
  form.querySelectorAll("[data-kind]").forEach((btn) =>
    btn.addEventListener("click", () => {
      draft.kind = btn.dataset.kind;
      render();
    })
  );
  const amountInput = form.querySelector("#adjust-amount");
  amountInput.addEventListener("input", () => (draft.amount = amountInput.value));
  const noteInput = form.querySelector("#adjust-note");
  noteInput.value = draft.note; // a property, since escapeHtml() leaves quotes alone
  noteInput.addEventListener("input", () => (draft.note = noteInput.value));
  form.querySelector('[data-action="adjust"]').addEventListener("click", (e) => {
    e.target.disabled = true; // a double tap must not give the bonus twice
    withError(async () => {
      const cents = Math.round(parseFloat(draft.amount || "0") * 100);
      const note = draft.note.trim();
      if (!(cents > 0)) throw new Error(t("accounting.amountPositive"));
      if (deducting && cents > balanceCents) throw new Error(t("accounting.amountExceedsBalance"));
      if (deducting && !note) throw new Error(t("accounting.reasonRequired"));
      await call("CreateAdjustment", { childId, amount: { cents: deducting ? -cents : cents }, note });
      if (adjustmentDraft === draft) adjustmentDraft = null;
      await loadFamilyData();
    });
  });
  card.appendChild(form);
  return card;
}

// This-month/last-month totals as a stat strip (matching the child summary
// cards elsewhere), with an expandable row underneath listing every month
// on record for this one child — including months whose occurrence rows
// have long since been purged, via ListMonthlyEarnings' merge of live and
// compacted totals.
function renderMonthlyEarningsCard(childId) {
  const months = state.monthlyEarningsByChild[childId] || [];
  const thisMonth = months[0] || null;
  const lastMonth = months[1] || null;
  const card = el(`
    <div class="card">
      <div class="grid-2 stat-strip" style="margin-top:0;">
        <div class="stat"><div class="value">${formatAmount(thisMonth ? thisMonth.earned : { cents: 0 })}</div><div class="label">${escapeHtml(t("accounting.earnedThisMonth"))}</div></div>
        <div class="stat"><div class="value">${formatAmount(lastMonth ? lastMonth.earned : { cents: 0 })}</div><div class="label">${escapeHtml(t("accounting.earnedLastMonth"))}</div></div>
      </div>
    </div>
  `);

  const expanded = expandedMonthlyChildId === childId;
  const toggle = el(`
    <div class="row expandable">
      <span>${escapeHtml(t("accounting.monthlyBreakdown"))}</span>
      <span class="material-symbols-outlined chevron">${expanded ? "expand_less" : "expand_more"}</span>
    </div>
  `);
  toggle.addEventListener("click", () => {
    expandedMonthlyChildId = expanded ? null : childId;
    render();
  });
  card.appendChild(toggle);

  if (expanded) {
    const detail = el(`<div class="row-detail"></div>`);
    if (!months.length) {
      detail.appendChild(el(`<p class="empty">${escapeHtml(t("accounting.noMonthlyEarnings"))}</p>`));
    } else {
      // Months read as bare names ("August", "July", …) for the current
      // year, the year itself being implied; a heading marks the boundary
      // the first time the list crosses into an earlier one, and again for
      // every year after that — so a table spanning several years reads as
      // "February / January / 2025 / December / … / 2024 / December / …"
      // rather than repeating the year on every single row.
      let yearShown = new Date().getFullYear();
      months.forEach((m) => {
        const year = Number(m.yearMonth.split("-")[0]);
        if (year !== yearShown) {
          detail.appendChild(el(`<div class="section-label occurrence-group">${escapeHtml(String(year))}</div>`));
          yearShown = year;
        }
        detail.appendChild(el(`
          <div class="row">
            <span>${escapeHtml(formatMonthName(m.yearMonth))}</span>
            <strong>${formatAmount(m.earned)}</strong>
          </div>
        `));
      });
    }
    card.appendChild(detail);
  }

  return card;
}

export function renderAccountingTab() {
  const wrap = el(`<div></div>`);
  const summaries = state.summaries;

  if (!summaries.length) {
    wrap.appendChild(el(`<div class="card"><p class="empty">${escapeHtml(t("accounting.noChildren"))}</p></div>`));
    return wrap;
  }

  // One child's figures, forms and history are separate
  // cards under a heading naming them, rather than cards nested inside a
  // card — nesting read as depth that isn't there, and on a phone the
  // doubled padding cost most of the usable width.
  summaries.forEach((s) => {
    const wrapForChild = el(`<div style="margin-bottom:8px;"></div>`);
    wrapForChild.appendChild(
      el(`
        <div class="row" style="border-bottom:none;padding-bottom:6px;">
          <div class="task-row-main">
            ${avatarHtml(s.child, "lg")}
            <div class="task-row-text"><div class="task-title">${escapeHtml(s.child.name)}</div></div>
          </div>
        </div>
      `)
    );
    const card = el(`
      <div class="card">
        <div class="grid-2">
          <div class="stat"><div class="value">${formatAmount(s.earnedLast7Days)}</div><div class="label">${escapeHtml(t("accounting.last7Days"))}</div></div>
          <div class="stat"><div class="value">${formatAmount(s.balance)}</div><div class="label">${escapeHtml(t("accounting.balanceOwed"))}</div></div>
        </div>
      </div>
    `);
    wrapForChild.appendChild(card);
    wrapForChild.appendChild(renderMonthlyEarningsCard(s.child.id));
    const balanceCents = Number((s.balance && s.balance.cents) || 0);
    const balanceKr = balanceCents / 100;
    const payoutForm = el(`
      <div class="card">
        <h3>${escapeHtml(t("accounting.payoutHeading"))}</h3>
        <div class="field">
          <label>${escapeHtml(labelWithCurrencyUnit(t("accounting.amountLabel")))}</label>
          <p class="hint" style="margin:-2px 0 6px;">${escapeHtml(t("accounting.amountHint"))}</p>
          <input type="number" min="0.01" max="${balanceKr}" step="0.5" inputmode="decimal" class="input-full" id="payout-amount-${s.child.id}" value="${balanceKr.toFixed(2)}" />
        </div>
        <div class="field">
          <label>${escapeHtml(t("accounting.noteLabel"))}</label>
          <input type="text" class="input-full" id="payout-note-${s.child.id}" />
        </div>
        <div class="actions stack" style="margin-top:16px;">
          <button data-action="pay">${escapeHtml(t("accounting.payFull"))}</button>
        </div>
      </div>
    `);
    const amountInput = payoutForm.querySelector(`#payout-amount-${s.child.id}`);
    const payBtn = payoutForm.querySelector('[data-action="pay"]');
    const updatePayButtonLabel = () => {
      const amountCents = Math.round(parseFloat(amountInput.value || "0") * 100);
      payBtn.textContent = amountCents === balanceCents ? t("accounting.payFull") : t("accounting.payPartial");
    };
    amountInput.addEventListener("input", updatePayButtonLabel);
    payBtn.addEventListener("click", () =>
      withError(async () => {
        const amountCents = Math.round(parseFloat(amountInput.value || "0") * 100);
        const note = payoutForm.querySelector(`#payout-note-${s.child.id}`).value.trim();
        if (!(amountCents > 0)) throw new Error(t("accounting.amountPositive"));
        if (amountCents > balanceCents) throw new Error(t("accounting.amountExceedsBalance"));
        await call("CreatePayout", {
          childId: s.child.id,
          fullPayout: amountCents === balanceCents,
          amount: { cents: amountCents },
          note,
        });
        await loadFamilyData();
      })
    );
    wrapForChild.appendChild(payoutForm);

    wrapForChild.appendChild(renderAdjustmentCard(s.child.id, balanceCents));

    const history = balanceHistory(s.child.id);
    const histCard = el(`<div class="card"><h3>${escapeHtml(t("accounting.historyHeading"))}</h3></div>`);
    if (!history.length) histCard.appendChild(el(`<p class="empty">${escapeHtml(t("accounting.noHistory"))}</p>`));
    history.forEach((entry) => histCard.appendChild(renderHistoryEntry(entry)));
    wrapForChild.appendChild(histCard);
    wrap.appendChild(wrapForChild);
  });

  return wrap;
}
