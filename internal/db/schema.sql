-- Timestamp columns store RFC3339 UTC strings (e.g. "2024-01-02T15:04:05Z")
-- formatted and parsed explicitly in Go, rather than relying on the sqlite
-- driver's DECLTYPE-based auto-conversion, which is lost across aggregate
-- functions like MAX(). A plain TEXT column keeps behavior identical for
-- direct reads and aggregates alike.

CREATE TABLE IF NOT EXISTS families (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    created_at TEXT NOT NULL,
    -- A secret bearer token for the family's Today-tab kiosk dashboard
    -- (see internal/server/dashboard.go). NULL means the dashboard hasn't
    -- been set up. Its uniqueness is enforced by idx_families_dashboard_key
    -- in migrate(), not inline here — SQLite's ALTER TABLE ADD COLUMN can't
    -- add a UNIQUE column, so both the fresh-create and migrated-database
    -- paths need to go through the same index-based route anyway.
    dashboard_key TEXT,
    -- IANA time zone name the family's days are counted in; '' = UTC.
    -- Added by migrate() on older databases.
    time_zone TEXT NOT NULL DEFAULT '',
    -- Whether the children's streaks are counted and shown.
    streaks_enabled INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    family_id TEXT NOT NULL REFERENCES families(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('parent', 'child')),
    created_at TEXT NOT NULL,
    -- The login identity (Auth0 "sub") bound to this user row, if any. Not
    -- unique: one login can be bound to more than one row (e.g. a child
    -- who's a member of two families), but never to two rows in the *same*
    -- family. NULL until an invitation is accepted (or the founding
    -- parent's first login).
    auth_subject TEXT,
    email TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_users_family ON users(family_id);
-- idx_users_auth_subject is created in migrate(), not here: schema.sql runs
-- unconditionally via CREATE TABLE IF NOT EXISTS, even against an old table
-- shape that doesn't have the auth_subject column yet, and creating an
-- index on a not-yet-existing column would fail outright.

CREATE TABLE IF NOT EXISTS tasks (
    id TEXT PRIMARY KEY,
    family_id TEXT NOT NULL REFERENCES families(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    price_cents INTEGER NOT NULL,
    -- Raw cron expression; only populated (and only meaningful) when
    -- repeat_mode = 'cron'.
    schedule TEXT NOT NULL,
    active INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    -- icon_type is 'emoji' or 'fontawesome' (empty string alongside an
    -- empty icon_value means no icon at all).
    icon_type TEXT NOT NULL DEFAULT '',
    icon_value TEXT NOT NULL DEFAULT '',
    -- 'once' (due once on start_date), 'weekly' (due on days_of_week every
    -- repeat_interval_weeks weeks, counted from start_date), or 'cron' (due
    -- whenever `schedule` matches).
    repeat_mode TEXT NOT NULL DEFAULT 'cron',
    -- Comma-separated 0=Sunday..6=Saturday, e.g. "1,3,5". Only meaningful
    -- for repeat_mode = 'weekly'.
    days_of_week TEXT NOT NULL DEFAULT '',
    repeat_interval_weeks INTEGER NOT NULL DEFAULT 1,
    -- YYYY-MM-DD. See the WeeklySchedule.anchor_date and OnceSchedule.date
    -- proto comments for what this means per repeat_mode.
    start_date TEXT NOT NULL DEFAULT '',
    -- 'mandatory' or 'optional'. Defaults to 'mandatory' so tasks created
    -- before this column existed keep behaving as they always have.
    classification TEXT NOT NULL DEFAULT 'mandatory',
    -- RFC3339 UTC, or NULL for a task that hasn't been deleted. Deletion is
    -- soft so that the occurrences a task produced outlive it, and so its
    -- schedule stays available to reconstruct past occurrences that were
    -- never completed. A deleted task generates no occurrences from this
    -- date onward. See the Task.deleted_at proto comment.
    deleted_at TEXT,
    -- YYYY-MM-DD, '' = since it was created. The first date the task's
    -- current schedule and assignments hold for. Dates before it exist only
    -- as stored occurrences: see freezeOccurrences.
    derived_from TEXT NOT NULL DEFAULT '',
    -- YYYY-MM-DD, '' = always. The first date the chore was a must-do; one
    -- missed before that doesn't break a streak.
    mandatory_from TEXT NOT NULL DEFAULT '',
    -- A tick by anyone but a parent sets claimed_at, not completed_at.
    needs_approval INTEGER NOT NULL DEFAULT 0,
    -- '' (every child), 'each_time' or 'weekly': see TaskRotation. Turns are
    -- counted from rotation_from, starting with position 0.
    rotation TEXT NOT NULL DEFAULT '',
    rotation_from TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_tasks_family ON tasks(family_id);

CREATE TABLE IF NOT EXISTS task_assignments (
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    child_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    -- The order children take turns in.
    position INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (task_id, child_id)
);
CREATE INDEX IF NOT EXISTS idx_task_assignments_child ON task_assignments(child_id);

-- One day's turn at a rotating chore given to another child. See SwapTurn.
CREATE TABLE IF NOT EXISTS turn_swaps (
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    due_date TEXT NOT NULL,
    child_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    PRIMARY KEY (task_id, due_date)
);

-- One instance of a task, for one child, on one date. A row exists once
-- something has been recorded about that instance; instances nothing has
-- happened to yet are derived from the task's schedule at read time and
-- never stored. See the TaskOccurrence proto for the full model.
CREATE TABLE IF NOT EXISTS task_occurrences (
    id TEXT PRIMARY KEY,
    -- Deliberately NOT a foreign key. A task can be deleted, and the
    -- occurrences it produced must outlive it — a cascade here is exactly
    -- the bug this table replaces, where deleting a task erased the
    -- earnings that justified payouts already made. Kept as a plain
    -- historical reference so occurrences can still be grouped by task.
    task_id TEXT NOT NULL,
    child_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    family_id TEXT NOT NULL REFERENCES families(id) ON DELETE CASCADE,
    due_date TEXT NOT NULL,
    -- What this occurrence was worth, fixed when the row was written and
    -- never revised.
    --
    -- The only thing copied here rather than read from the task, because
    -- money is the only thing rewriting would falsify. Title, description
    -- and icon resolve live from task_id instead: deletion is soft, so the
    -- task row outlives every occurrence it produced (and is itself purged
    -- only once they have all aged out), which means renaming a chore
    -- corrects it everywhere — the same treatment a child's name already
    -- gets.
    amount_cents INTEGER NOT NULL,
    -- NULL means the occurrence is due but not completed. Every earnings
    -- query MUST filter on this being non-NULL, or amounts for chores
    -- nobody did inflate the balance.
    completed_at TEXT,
    -- When a child or the kiosk ticked off a chore that needs approval.
    -- Cleared when a parent approves (completed_at is set) or declines.
    -- Apart from completed_at so no earnings query can count one.
    claimed_at TEXT,
    UNIQUE (task_id, child_id, due_date)
);
CREATE INDEX IF NOT EXISTS idx_occurrences_child ON task_occurrences(child_id);
CREATE INDEX IF NOT EXISTS idx_occurrences_family_due ON task_occurrences(family_id, due_date);
-- Covering partial indexes for the balance aggregates in computeSummary.
-- The column order matters: each one carries amount_cents as its last
-- column so the SUM is answered from the index alone, without touching the
-- table. Measured on a 50k-row family, these take ListChildSummaries from
-- ~90ms to ~6ms; at 200k rows it's ~515ms to ~148ms. Two indexes rather
-- than one because the queries split into completed_at-bounded and
-- due_date-bounded shapes, and a single index makes the planner pick wrong
-- for whichever half it doesn't fit.
CREATE INDEX IF NOT EXISTS idx_occurrences_earned_by_completed
    ON task_occurrences(child_id, completed_at, amount_cents) WHERE completed_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_occurrences_earned_by_due
    ON task_occurrences(child_id, due_date, amount_cents) WHERE completed_at IS NOT NULL;

-- What a child earned before their occurrence rows were purged.
--
-- Occurrence history is kept for a bounded window (see retentionDays in
-- internal/server), but a balance is money owed and must stay exact
-- forever. Deleting the rows a balance was computed from is precisely the
-- bug task_occurrences exists to prevent — it would leave a child who was
-- paid out from older earnings owing the difference. So the purge moves
-- value rather than destroying it: the amounts it removes are added here,
-- in the same transaction as the DELETE.
--
-- The invariant, which the reconciliation test asserts directly:
--
--   carried_earned_cents + SUM(remaining completed occurrences)
--
-- is unchanged by a purge. That is also why the earnings queries are NOT
-- bounded by the retention window — they sum whatever rows still exist,
-- so the total is correct whether or not a purge has run yet.
CREATE TABLE IF NOT EXISTS child_ledger (
    child_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    carried_earned_cents INTEGER NOT NULL DEFAULT 0,
    -- When the most recent purge rolled amounts in here; diagnostic only.
    updated_at TEXT
);

-- The month-by-month counterpart to child_ledger. child_ledger keeps a
-- purge's earnings recoverable as a single running number, because that's
-- all a balance needs; this table keeps the same earnings recoverable one
-- calendar month at a time, because a month-by-month display (Balance's
-- per-child earnings history) can't be rebuilt from task_occurrences once
-- the rows it would sum have been purged. Populated by the same purge, in
-- the same transaction, from the same rows, before they're deleted.
CREATE TABLE IF NOT EXISTS child_monthly_earnings (
    child_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    year_month TEXT NOT NULL, -- "YYYY-MM"
    earned_cents INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (child_id, year_month)
);

CREATE TABLE IF NOT EXISTS payouts (
    id TEXT PRIMARY KEY,
    child_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    family_id TEXT NOT NULL REFERENCES families(id) ON DELETE CASCADE,
    amount_cents INTEGER NOT NULL,
    full_payout INTEGER NOT NULL DEFAULT 0,
    note TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_payouts_child ON payouts(child_id);
-- Covering, for the same reason as the task_occurrences pair above: the
-- paid-out half of every child's balance is answered from the index alone.
CREATE INDEX IF NOT EXISTS idx_payouts_child_amount ON payouts(child_id, amount_cents);

-- Bonuses (positive) and deductions (negative): money that moved a child's
-- balance without being earned by a chore or paid out. The third term of a
-- balance, next to earnings and payouts, and like payouts kept forever.
CREATE TABLE IF NOT EXISTS adjustments (
    id TEXT PRIMARY KEY,
    child_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    family_id TEXT NOT NULL REFERENCES families(id) ON DELETE CASCADE,
    amount_cents INTEGER NOT NULL CHECK (amount_cents != 0),
    note TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_adjustments_child_amount ON adjustments(child_id, amount_cents);
CREATE INDEX IF NOT EXISTS idx_adjustments_family ON adjustments(family_id, created_at);

-- What a child is saving up for, one at a time. Compared with the balance to
-- show progress, and never part of it.
CREATE TABLE IF NOT EXISTS savings_goals (
    child_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    amount_cents INTEGER NOT NULL CHECK (amount_cents > 0),
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS invitations (
    id TEXT PRIMARY KEY,
    family_id TEXT NOT NULL REFERENCES families(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    email TEXT NOT NULL DEFAULT '',
    token TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    accepted_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_invitations_family ON invitations(family_id);

-- Small generic key/value store for app-wide config that isn't tied to any
-- family — currently just the generated VAPID keypair used to sign Web Push
-- messages.
CREATE TABLE IF NOT EXISTS app_settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- One row per browser/device that has enabled push notifications, tied to
-- whichever user was active there at the time. endpoint is unique so
-- re-subscribing (e.g. after the browser rotates it, or re-enabling after
-- disabling) replaces the old row instead of accumulating stale ones.
CREATE TABLE IF NOT EXISTS push_subscriptions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    family_id TEXT NOT NULL REFERENCES families(id) ON DELETE CASCADE,
    endpoint TEXT NOT NULL UNIQUE,
    p256dh TEXT NOT NULL,
    auth TEXT NOT NULL,
    created_at TEXT NOT NULL,
    -- UI language the device subscribed with; notifications to it are
    -- written in it. '' = English. Added by migrate() on older databases.
    lang TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_push_subscriptions_family ON push_subscriptions(family_id);

-- A personal access token authenticates as a login identity (an Auth0
-- "sub"), not as any one users row — the same as a session cookie doesn't
-- belong to one family either. That's why this references auth_subject
-- rather than a users.id foreign key: the same login can be bound to
-- several users rows (one per family) or, after being removed from every
-- family, to none at all, and the token keeps working as "that login" in
-- either case. A token for a login no longer bound anywhere simply fails
-- every membership check downstream, the same as a lingering session
-- cookie for that identity would.
--
-- identity_name/identity_email are a snapshot of the creating session's
-- Identity, not read from any users row, so they stay available to
-- reconstruct a full auth.Identity even for that no-longer-bound case. See
-- internal/server/tokens.go.
--
-- token_hash is SHA-256 of the raw bearer value; the raw value itself is
-- never stored anywhere, only returned once at creation time.
CREATE TABLE IF NOT EXISTS personal_access_tokens (
    id TEXT PRIMARY KEY,
    auth_subject TEXT NOT NULL,
    name TEXT NOT NULL,
    identity_name TEXT NOT NULL DEFAULT '',
    identity_email TEXT NOT NULL DEFAULT '',
    token_hash TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL,
    last_used_at TEXT,
    -- Space-separated permission names (internal/server/tokenperms.go).
    -- NULL only for a token created before permissions existed.
    permissions TEXT,
    -- NULL = never expires.
    expires_at TEXT,
    -- Space-separated family ids the token is limited to; NULL = every
    -- family the login is bound to.
    family_ids TEXT
);
CREATE INDEX IF NOT EXISTS idx_personal_access_tokens_auth_subject ON personal_access_tokens(auth_subject);

-- Login sessions (see internal/auth.SQLSessionStore). Kept here rather than
-- in memory so a restart or deploy doesn't log everyone out. Only a hash of
-- the cookie token is stored, like personal_access_tokens.token_hash.
CREATE TABLE IF NOT EXISTS sessions (
    token_hash TEXT PRIMARY KEY,
    auth_subject TEXT NOT NULL,
    identity_name TEXT NOT NULL DEFAULT '',
    identity_email TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);
