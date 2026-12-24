// Applies the theme (Settings > Theme) before first paint, so the app never
// flashes its default theme first on a device that picked something else.
// Loaded as a blocking <script src> in <head> of every page, which runs just
// as early as an inline script did — and inline script is off the table under
// the Content-Security-Policy (see web/security.go). A standalone copy of
// applyTheme() in app/helpers.js, which loads too late in <body> to beat
// paint; keep the two in step.

// The holiday theme for a date (the device's own), or "". A global, like
// i18n.js's, so app/helpers.js needn't work it out a second time.
function seasonalTheme(date) {
  var year = date.getFullYear();
  var month = date.getMonth() + 1;
  var day = date.getDate();
  if (month === 12 || (month === 1 && day <= 6)) return "christmas";
  if (month === 10 && day >= 24) return "halloween";
  // Norway's national day means little anywhere else.
  if (month === 5 && day >= 10 && day <= 17 && Intl.DateTimeFormat().resolvedOptions().timeZone === "Europe/Oslo") return "may-17";
  // From the Friday before Palm Sunday to Easter Monday. Easter Sunday by the
  // anonymous Gregorian algorithm.
  var a = year % 19;
  var b = Math.floor(year / 100);
  var c = year % 100;
  var h = (19 * a + b - Math.floor(b / 4) - Math.floor((b - Math.floor((b + 8) / 25) + 1) / 3) + 15) % 30;
  var l = (32 + 2 * (b % 4) + 2 * Math.floor(c / 4) - h - (c % 4)) % 7;
  var m = Math.floor((a + 11 * h + 22 * l) / 451);
  var n = h + l - 7 * m + 114;
  // UTC, so a clock change in between can't cost a day.
  var easter = Date.UTC(year, Math.floor(n / 31) - 1, (n % 31) + 1);
  var fromEaster = (Date.UTC(year, month - 1, day) - easter) / 864e5;
  return fromEaster >= -9 && fromEaster <= 1 ? "easter" : "";
}

(function () {
  var theme = localStorage.getItem("chores.theme");
  if (theme === "space-invaders") theme = "hacker";
  if (localStorage.getItem("chores.seasonalThemes")) theme = seasonalTheme(new Date()) || theme;
  if (theme) document.documentElement.setAttribute("data-theme", theme);
  var meta = document.getElementById("theme-color-meta");
  if (meta) meta.setAttribute("content", getComputedStyle(document.documentElement).getPropertyValue("--bg").trim());
})();
