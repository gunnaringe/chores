// Savings goals: what a child is saving up for, measured against their
// balance. The child's own page can change it; the Today tab and the kiosk
// show the same progress read-only.

import { call } from "./api.js";
import { loadFamilyData, withError } from "./state.js";
import { el, escapeHtml, formatAmount, labelWithCurrencyUnit } from "./helpers.js";
import { render } from "./shell.js";

// The open goal form, if any: { childId, title, amount }. Kept here so a
// refused attempt, which re-renders the page, doesn't empty the fields.
let goalDraft = null;
let confirmingRemoveGoal = false;

export function resetGoalUiState() {
  goalDraft = null;
  confirmingRemoveGoal = false;
}

// Title, bar and "250 of 400". Null without a goal.
export function renderGoalProgress(summary) {
  const goal = summary.goal;
  if (!goal) return null;
  const target = Number(goal.amount.cents);
  const saved = Math.max(0, Number((summary.balance && summary.balance.cents) || 0));
  const reached = saved >= target;
  // Rounded down: 99.6% isn't there yet, and shouldn't say 100.
  const percent = reached ? 100 : Math.floor((saved / target) * 100);
  const progress = el(`
    <div class="goal${reached ? " reached" : ""}">
      <div class="goal-head">
        <span class="material-symbols-outlined">${reached ? "celebration" : "savings"}</span>
        <span class="goal-title">${escapeHtml(goal.title)}</span>
        <span class="goal-percent">${percent} %</span>
      </div>
      <div class="goal-bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${percent}"><div style="width:${percent}%;"></div></div>
      <div class="hint">${escapeHtml(
        reached ? t("goal.reached") : t("goal.progress", { saved: formatAmount({ cents: saved }), target: formatAmount(goal.amount) })
      )}</div>
    </div>
  `);
  // A property, not escapeHtml(), which leaves quotes alone.
  progress.querySelector(".goal-bar").setAttribute("aria-label", goal.title);
  return progress;
}

// The card on a child's own page: progress, and adding, changing or
// removing the goal.
export function renderGoalCard(summary) {
  const childId = summary.child.id;
  const goal = summary.goal;
  const card = el(`<div class="card"><h2>${escapeHtml(t("goal.heading"))}</h2></div>`);
  if (goalDraft && goalDraft.childId === childId) {
    card.appendChild(renderGoalForm(childId, goalDraft));
    return card;
  }

  const button = (label, className, onClick) => {
    const btn = el(`<button type="button" class="${className}">${escapeHtml(label)}</button>`);
    btn.addEventListener("click", onClick);
    return btn;
  };
  const edit = () => {
    goalDraft = { childId, title: goal ? goal.title : "", amount: goal ? String(Number(goal.amount.cents) / 100) : "" };
    render();
  };
  const setConfirming = (value) => () => {
    confirmingRemoveGoal = value;
    render();
  };

  const actions = el(`<div class="actions" style="margin-top:12px;"></div>`);
  if (!goal) {
    card.appendChild(el(`<p class="empty">${escapeHtml(t("goal.empty"))}</p>`));
    actions.appendChild(button(t("goal.add"), "secondary", edit));
  } else {
    card.appendChild(renderGoalProgress(summary));
    if (confirmingRemoveGoal) {
      actions.appendChild(
        button(t("goal.confirmRemove"), "danger", () =>
          withError(async () => {
            confirmingRemoveGoal = false;
            await call("DeleteSavingsGoal", { childId });
            await loadFamilyData();
          })
        )
      );
      actions.appendChild(button(t("taskList.cancel"), "secondary", setConfirming(false)));
    } else {
      actions.appendChild(button(t("goal.change"), "secondary", edit));
      actions.appendChild(button(t("goal.remove"), "secondary", setConfirming(true)));
    }
  }
  card.appendChild(actions);
  return card;
}

function renderGoalForm(childId, draft) {
  const form = el(`
    <form novalidate>
      <div class="field">
        <label for="goal-title">${escapeHtml(t("goal.titleLabel"))}</label>
        <input type="text" class="input-full" id="goal-title" maxlength="60" autocomplete="off" />
      </div>
      <div class="field">
        <label for="goal-amount">${escapeHtml(labelWithCurrencyUnit(t("goal.amountLabel")))}</label>
        <input type="number" min="0.01" step="0.5" inputmode="decimal" class="input-full" id="goal-amount" />
      </div>
      <div class="actions" style="margin-top:16px;">
        <button type="submit">${escapeHtml(t("goal.save"))}</button>
        <button type="button" class="secondary" data-action="cancel">${escapeHtml(t("taskList.cancel"))}</button>
      </div>
    </form>
  `);
  [["#goal-title", "title"], ["#goal-amount", "amount"]].forEach(([selector, key]) => {
    const input = form.querySelector(selector);
    input.value = draft[key];
    input.addEventListener("input", () => (draft[key] = input.value));
  });
  form.querySelector('[data-action="cancel"]').addEventListener("click", () => {
    goalDraft = null;
    render();
  });
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    withError(async () => {
      const cents = Math.round(parseFloat(draft.amount || "0") * 100);
      if (!draft.title.trim()) throw new Error(t("goal.titleRequired"));
      if (!(cents > 0)) throw new Error(t("accounting.amountPositive"));
      await call("SetSavingsGoal", { childId, title: draft.title.trim(), amount: { cents } });
      if (goalDraft === draft) goalDraft = null;
      await loadFamilyData();
    });
  });
  return form;
}
