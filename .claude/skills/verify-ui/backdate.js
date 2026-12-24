// Gives freshly created demo tasks a past, by writing created_at straight
// into the dev database.
//
// The server refuses to complete a chore for a date before its task
// existed (or one in the future), so seeding history through the API alone
// can't reach further back than yesterday, and the API deliberately has no
// way to backdate a task. Demo data needs months of history, so this edits
// the row directly: fine for the throwaway dev database, never for a real
// one. Uses Node's built-in SQLite (Node 22.5+), so it still needs nothing
// installed.

const DEFAULT_DB = process.env.CHORES_DB || "/tmp/chores-dev.db"; // scripts/dev-up.sh's DB

function backdateTasks(taskIds, createdAt, dbPath = DEFAULT_DB) {
  // Required lazily: node:sqlite prints an ExperimentalWarning on load.
  const { DatabaseSync } = require("node:sqlite");
  const db = new DatabaseSync(dbPath);
  try {
    db.exec("PRAGMA busy_timeout = 5000");
    const stmt = db.prepare("UPDATE tasks SET created_at = ?, mandatory_from = '', rotation_from = CASE rotation WHEN '' THEN '' ELSE substr(?, 1, 10) END WHERE id = ?");
    for (const id of taskIds) {
      if (stmt.run(createdAt, createdAt, id).changes !== 1) {
        throw new Error(`task ${id} not found in ${dbPath}; pass --db (or CHORES_DB) if the server uses another database`);
      }
    }
  } finally {
    db.close();
  }
}

module.exports = { backdateTasks, DEFAULT_DB };
