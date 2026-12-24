// The Connect API client. call() speaks the Connect protocol's unary JSON
// encoding directly (no generated client); every request in the app goes
// through it. Also the deployment config the server hands the page.

import { state } from "./state.js";

const API = "/chores.v1.ChoresService";

// How a kiosk (see dashboard.js) authorizes itself instead of a session.
const DASHBOARD_KEY_HEADER = "X-Dashboard-Key";

// Server errors a person can actually run into, by the server's own English
// message (or its start, when it ends in a variable part). The server has no
// idea which language the page is in, so the words live in i18n.js. Anything
// not listed falls back to a sentence for its error code, below.
// TestServerErrorsAreTranslated (web/errors_test.go) fails if one of these
// messages is reworded in Go, which would silently bring the English back.
const ERROR_KEYS_BY_MESSAGE = [
  ["due_date is in the future", "errors.futureDate"],
  ["only a parent can change a chore from before yesterday", "errors.tooLongAgo"],
  ["task is not due on due_date", "errors.notDue"],
  ["the task is already ticked off", "errors.alreadyTicked"],
  ["amount must be greater than zero", "accounting.amountPositive"],
  ["amount exceeds the child's outstanding balance", "accounting.amountExceedsBalance"],
  ["you're the last parent in this family", "errors.lastParent"],
  ["invitation was already accepted", "errors.invitationUsed"],
  ["invalid schedule ", "errors.badSchedule"],
  ["bonus is already paid out", "errors.bonusPaidOut"],
  ["amount is too large", "errors.amountTooLarge"],
];

const ERROR_KEYS_BY_CODE = {
  not_found: "errors.notFound",
  permission_denied: "errors.notAllowed",
  unavailable: "errors.server",
  internal: "errors.server",
  unknown: "errors.server",
};

function errorText(code, message, status) {
  const known = ERROR_KEYS_BY_MESSAGE.find(([start]) => message.startsWith(start));
  if (known) return t(known[1]);
  if (ERROR_KEYS_BY_CODE[code]) return t(ERROR_KEYS_BY_CODE[code]);
  // No Connect error body at all: a proxy's error page, the app restarting.
  if (!code && status >= 500) return t("errors.server");
  // Mostly invalid input the form should have caught first. Keep the
  // server's words, or nobody could tell which field it means.
  return message ? t("errors.withDetail", { detail: message }) : t("errors.server");
}

export async function call(method, req) {
  const headers = { "Content-Type": "application/json" };
  if (state.dashboardMode && state.dashboardKey) {
    headers[DASHBOARD_KEY_HEADER] = state.dashboardKey;
  }
  let res;
  try {
    res = await fetch(`${API}/${method}`, {
      method: "POST",
      headers,
      body: JSON.stringify(req || {}),
    });
  } catch (_) {
    // fetch() only rejects when no response came back at all, with a
    // browser-specific English message ("Load failed" on an iPhone).
    throw new Error(t("errors.offline"));
  }
  if (res.status === 401) {
    // A kiosk has no Auth0 session to redirect through — a 401 here just
    // means its dashboard key didn't work, which the key-prompt screen
    // handles as its own error rather than sending a wall-mounted device
    // off to a login page it can never complete.
    if (state.dashboardMode) {
      throw new Error(t("dashboard.invalidKey"));
    }
    window.location.href = "/auth/login";
    throw new Error("Login required");
  }
  if (!res.ok) {
    let body = {};
    try {
      body = await res.json();
    } catch (_) {}
    throw new Error(errorText(body.code, body.message || "", res.status));
  }
  if (res.status === 204) return {};
  const text = await res.text();
  return text ? JSON.parse(text) : {};
}

// Deployment settings from the server (see web/client_config.go). Fetched
// once at startup without blocking anything: nothing on the first screen
// needs it, only the API example in Settings, long after this resolves.
export let clientConfig = {};
fetch("/client-config.json")
  .then((res) => res.json())
  .then((c) => (clientConfig = c))
  .catch(() => {});
