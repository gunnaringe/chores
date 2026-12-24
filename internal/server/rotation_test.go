package server

import (
	"context"
	"slices"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
	"github.com/gunnaringe/chores/internal/scheduling"
)

const (
	eachTime = v1.TaskRotation_TASK_ROTATION_EACH_TIME
	weekly   = v1.TaskRotation_TASK_ROTATION_WEEKLY
)

type rotationFixture struct {
	completionFixture
	ada, ben, cleo string
}

// A daily chore the three children have taken turns at for 30 days.
func newRotationFixture(t *testing.T, rotation v1.TaskRotation) rotationFixture {
	t.Helper()
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	r := rotationFixture{completionFixture: f, ada: f.childID}
	for name, id := range map[string]*string{"Ben": &r.ben, "Cleo": &r.cleo} {
		u, err := f.s.CreateUser(f.parent, connect.NewRequest(&v1.CreateUserRequest{FamilyId: f.family, Name: name, Role: v1.UserRole_USER_ROLE_CHILD}))
		if err != nil {
			t.Fatal(err)
		}
		*id = u.Msg.User.Id
	}
	task, err := f.s.CreateTask(f.parent, connect.NewRequest(&v1.CreateTaskRequest{
		FamilyId: f.family, Title: "Bins", Schedule: cronSchedule("0 0 * * *"), Price: money(100),
		ChildIds: []string{r.ada, r.ben, r.cleo}, Rotation: rotation,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := task.Msg.Task.TurnChildId; rotation != 0 && got != r.ada {
		t.Errorf("the first child starts: turn = %s", r.name(got))
	}
	if _, err := f.s.DeleteTask(f.parent, connect.NewRequest(&v1.DeleteTaskRequest{TaskId: f.taskID})); err != nil {
		t.Fatal(err)
	}
	r.taskID = task.Msg.Task.Id
	backdateTask(t, f.s, r.taskID, formatTime(nowUTC().AddDate(0, 0, -30)))
	return r
}

func (r rotationFixture) name(id string) string {
	return map[string]string{r.ada: "Ada", r.ben: "Ben", r.cleo: "Cleo"}[id]
}

func (r rotationFixture) change(t *testing.T, change func(*v1.UpdateTaskRequest)) *v1.Task {
	t.Helper()
	task, err := r.s.getTask(r.parent, r.taskID)
	if err != nil {
		t.Fatal(err)
	}
	req := &v1.UpdateTaskRequest{TaskId: r.taskID, Title: "Bins", Schedule: task.Schedule, Price: task.Price, ChildIds: task.ChildIds, Active: true}
	change(req)
	resp, err := r.s.UpdateTask(r.parent, connect.NewRequest(req))
	if err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	return resp.Msg.Task
}

// Who has the chore on each date from start to end, days from today.
func (r rotationFixture) who(t *testing.T, start, end int) []string {
	t.Helper()
	resp, err := r.s.ListTaskOccurrences(r.parent, connect.NewRequest(&v1.ListTaskOccurrencesRequest{FamilyId: r.family, StartDate: daysFromToday(start), EndDate: daysFromToday(end)}))
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, end-start+1)
	for _, o := range resp.Msg.Occurrences {
		// A past day of a child since taken off the chore is closed, and
		// still theirs in History.
		if o.TaskId != r.taskID || (o.Closed && o.DueDate >= daysFromToday(0)) {
			continue
		}
		for i := range out {
			if o.DueDate == daysFromToday(start+i) {
				out[i] += r.name(o.ChildId)
			}
		}
	}
	return out
}

func want(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

func TestRotation_EachTime(t *testing.T) {
	r := newRotationFixture(t, eachTime) // Ada 30 days ago, so Ada today
	want(t, "turns", r.who(t, -4, 2), "Cleo", "Ada", "Ben", "Cleo", "Ada", "Ben", "Cleo")

	if err := r.complete(r.kiosk, daysFromToday(0)); err != nil {
		t.Errorf("on her turn: %v", err)
	}
	r.childID = r.ben
	if err := r.complete(r.parent, daysFromToday(0)); codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("out of turn: %v, want invalid_argument", err)
	}
}

func TestRotation_EditsKeepTheTurnAndThePast(t *testing.T) {
	r := newRotationFixture(t, eachTime)
	before := r.who(t, -10, -1)
	check := func(what string, days ...string) {
		t.Helper()
		want(t, what+", the past", r.who(t, -10, -1), before...)
		want(t, what, r.who(t, 0, len(days)-1), days...)
	}
	r.change(t, func(q *v1.UpdateTaskRequest) { q.Price = money(200) })
	check("new price", "Ada", "Ben", "Cleo", "Ada")

	// The same three in another order is a new order; the same order from
	// another starting point isn't, so a client that sorts names is safe.
	r.change(t, func(q *v1.UpdateTaskRequest) { q.ChildIds = []string{r.ben, r.cleo, r.ada} })
	check("same circle", "Ada", "Ben", "Cleo")
	r.change(t, func(q *v1.UpdateTaskRequest) { q.ChildIds = []string{r.ben, r.ada, r.cleo} })
	check("another order", "Ada", "Cleo", "Ben")

	task := r.change(t, func(q *v1.UpdateTaskRequest) { q.TurnChildId = r.ben })
	if task.TurnChildId != r.ben {
		t.Errorf("turn = %s, want Ben", r.name(task.TurnChildId))
	}
	check("turn given to Ben", "Ben", "Ada", "Cleo")

	r.change(t, func(q *v1.UpdateTaskRequest) { q.ChildIds = []string{r.ada, r.cleo} })
	check("Ben taken off on his turn", "Ada", "Cleo", "Ada")

	everyone := v1.TaskRotation_TASK_ROTATION_UNSPECIFIED
	r.change(t, func(q *v1.UpdateTaskRequest) { q.Rotation = &everyone })
	want(t, "everyone, the past", r.who(t, -10, -1), before...)
	if got := r.who(t, 0, 0)[0]; len(got) != len("AdaCleo") {
		t.Errorf("everyone: %q, want Ada and Cleo", got)
	}
}

func TestRotation_RemovingAChildKeepsTheOthersPast(t *testing.T) {
	r := newRotationFixture(t, eachTime)
	want(t, "before", r.who(t, -3, 2), "Ada", "Ben", "Cleo", "Ada", "Ben", "Cleo")
	if _, err := r.s.RemoveChild(r.parent, connect.NewRequest(&v1.RemoveChildRequest{ChildId: r.ada})); err != nil {
		t.Fatal(err)
	}
	want(t, "after", r.who(t, -3, 2), "", "Ben", "Cleo", "Ben", "Cleo", "Ben")
}

// A tick taken back leaves a stored row, which mustn't keep the chore open
// for the child who no longer has the turn.
func TestRotation_ATakenBackTickDoesNotKeepTheTurn(t *testing.T) {
	r := newRotationFixture(t, eachTime)
	r.mustComplete(t, 0)
	if _, err := r.s.UncompleteTask(r.parent, connect.NewRequest(&v1.UncompleteTaskRequest{TaskId: r.taskID, ChildId: r.ada, DueDate: daysFromToday(0)})); err != nil {
		t.Fatal(err)
	}
	r.change(t, func(q *v1.UpdateTaskRequest) { q.TurnChildId = r.cleo })
	want(t, "today", r.who(t, 0, 0), "Cleo")
}

func TestRotation_Weekly(t *testing.T) {
	r := newRotationFixture(t, weekly)
	monday := mondayOfWeek(nowUTC())
	offset := 0
	for daysFromToday(offset) != scheduling.FormatDate(monday) {
		offset--
	}
	got := r.who(t, offset-14, offset+6)
	for week := range 3 {
		days := got[week*7 : week*7+7]
		if days[0] == "" || slices.ContainsFunc(days, func(d string) bool { return d != days[0] }) {
			t.Errorf("week %d: %v, want one child all week", week, days)
		}
	}
	if got[0] == got[7] || got[7] == got[14] || got[0] == got[14] {
		t.Errorf("three weeks, three children: %v", got)
	}
}

func TestUpdateTask_RefusesATurnForSomeoneElse(t *testing.T) {
	r := newRotationFixture(t, eachTime)
	_, err := r.s.UpdateTask(r.parent, connect.NewRequest(&v1.UpdateTaskRequest{
		TaskId: r.taskID, Title: "Bins", Schedule: cronSchedule("0 0 * * *"), Active: true, ChildIds: []string{r.ada, r.ben}, TurnChildId: r.cleo,
	}))
	if codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("err = %v, want invalid_argument", err)
	}
}

// Two edits in a row: the second one used to record the days before the
// first as missed by the children the chore has now.
func TestUpdateTask_ASecondEditLeavesEarlierDaysAlone(t *testing.T) {
	r := newRotationFixture(t, v1.TaskRotation_TASK_ROTATION_UNSPECIFIED)
	r.change(t, func(q *v1.UpdateTaskRequest) { q.ChildIds = []string{r.ada} })
	r.change(t, func(q *v1.UpdateTaskRequest) { q.ChildIds = []string{r.ada, r.ben, r.cleo} })
	f := r.completionFixture
	dave, err := f.s.CreateUser(f.parent, connect.NewRequest(&v1.CreateUserRequest{FamilyId: f.family, Name: "Dave", Role: v1.UserRole_USER_ROLE_CHILD}))
	if err != nil {
		t.Fatal(err)
	}
	r.change(t, func(q *v1.UpdateTaskRequest) { q.ChildIds = []string{dave.Msg.User.Id} })
	r.change(t, func(q *v1.UpdateTaskRequest) { q.Price = money(300) })
	var n int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM task_occurrences WHERE child_id = ?`, dave.Msg.User.Id).Scan(&n); err != nil || n != 0 {
		t.Errorf("Dave has %d recorded days from before the chore was theirs (%v), want 0", n, err)
	}
}

func (r rotationFixture) swap(ctx context.Context, childID string, day int) error {
	_, err := r.s.SwapTurn(ctx, connect.NewRequest(&v1.SwapTurnRequest{TaskId: r.taskID, ChildId: childID, DueDate: daysFromToday(day)}))
	return err
}

func (r rotationFixture) mustSwap(t *testing.T, childID string) {
	t.Helper()
	if err := r.swap(r.parent, childID, 0); err != nil {
		t.Fatalf("SwapTurn: %v", err)
	}
}

func TestSwapTurn_OnlyMovesToday(t *testing.T) {
	for _, tc := range []struct {
		rotation v1.TaskRotation
		child    func(rotationFixture) string
	}{
		{eachTime, func(r rotationFixture) string { return r.cleo }},
		{weekly, func(r rotationFixture) string {
			task, err := r.s.ListTasks(r.parent, connect.NewRequest(&v1.ListTasksRequest{FamilyId: r.family}))
			if err != nil {
				t.Fatal(err)
			}
			if task.Msg.Tasks[0].TurnChildId == r.cleo {
				return r.ben
			}
			return r.cleo
		}},
	} {
		r := newRotationFixture(t, tc.rotation)
		before := r.who(t, -10, 10)
		child := tc.child(r)
		r.mustSwap(t, child)

		swapped := slices.Clone(before)
		swapped[10] = r.name(child)
		want(t, "swapped", r.who(t, -10, 10), swapped...)

		tasks, err := r.s.ListTasks(r.parent, connect.NewRequest(&v1.ListTasksRequest{FamilyId: r.family}))
		if err != nil {
			t.Fatal(err)
		}
		if got := tasks.Msg.Tasks[0]; r.name(got.TurnChildId) != before[10] || got.SwappedToChildId != child {
			t.Errorf("task: turn %s, swapped to %s", r.name(got.TurnChildId), r.name(got.SwappedToChildId))
		}

		// An edit that leaves the turns alone leaves the swap too.
		r.change(t, func(q *v1.UpdateTaskRequest) { q.Price = money(200) })
		want(t, "after a new price", r.who(t, -10, 10), swapped...)

		r.mustSwap(t, tasks.Msg.Tasks[0].TurnChildId)
		want(t, "swapped back", r.who(t, -10, 10), before...)
	}
}

func TestSwapTurn_WhoCanTick(t *testing.T) {
	r := newRotationFixture(t, eachTime)
	// Ticked and taken back, so Ada has a stored row for today.
	r.mustComplete(t, 0)
	if err := r.swap(r.parent, r.ben, 0); codeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("already ticked: %v, want failed_precondition", err)
	}
	if _, err := r.s.UncompleteTask(r.parent, connect.NewRequest(&v1.UncompleteTaskRequest{TaskId: r.taskID, ChildId: r.ada, DueDate: daysFromToday(0)})); err != nil {
		t.Fatal(err)
	}
	r.mustSwap(t, r.ben)
	want(t, "today", r.who(t, 0, 0), "Ben")

	r.childID = r.cleo
	if err := r.complete(r.kiosk, daysFromToday(0)); codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("Cleo: %v, want invalid_argument", err)
	}
	r.childID = r.ben
	if err := r.complete(r.kiosk, daysFromToday(0)); err != nil {
		t.Errorf("Ben: %v", err)
	}
}

func TestSwapTurn_ThePastKeepsIt(t *testing.T) {
	r := newRotationFixture(t, eachTime)
	// As if it had been swapped yesterday, when it was Cleo's turn.
	if _, err := r.s.db.Exec(`INSERT INTO turn_swaps (task_id, due_date, child_id) VALUES (?, ?, ?)`, r.taskID, daysFromToday(-1), r.ben); err != nil {
		t.Fatal(err)
	}
	want(t, "yesterday", r.who(t, -2, 1), "Ben", "Ben", "Ada", "Ben")
	r.change(t, func(q *v1.UpdateTaskRequest) { q.TurnChildId = r.cleo })
	want(t, "after an edit", r.who(t, -2, 1), "Ben", "Ben", "Cleo", "Ada")
	if _, err := r.s.RemoveChild(r.parent, connect.NewRequest(&v1.RemoveChildRequest{ChildId: r.cleo})); err != nil {
		t.Fatal(err)
	}
	want(t, "Cleo removed", r.who(t, -2, 1), "Ben", "Ben", "Ada", "Ben")
}

func TestSwapTurn_ChangingTheTurnsDropsIt(t *testing.T) {
	r := newRotationFixture(t, eachTime)
	r.mustSwap(t, r.ben)
	r.change(t, func(q *v1.UpdateTaskRequest) { q.TurnChildId = r.cleo })
	want(t, "turn given to Cleo", r.who(t, 0, 2), "Cleo", "Ada", "Ben")

	r.mustSwap(t, r.ben)
	r.change(t, func(q *v1.UpdateTaskRequest) { q.ChildIds = []string{r.cleo, r.ada} })
	want(t, "Ben taken off", r.who(t, 0, 2), "Cleo", "Ada", "Cleo")

	r.mustSwap(t, r.ada)
	if _, err := r.s.RemoveChild(r.parent, connect.NewRequest(&v1.RemoveChildRequest{ChildId: r.ada})); err != nil {
		t.Fatal(err)
	}
	want(t, "Ada removed", r.who(t, 0, 1), "Cleo", "Cleo")
}

func TestSwapTurn_Refuses(t *testing.T) {
	r := newRotationFixture(t, eachTime)
	for what, tc := range map[string]struct {
		err  error
		want connect.Code
	}{
		"the kiosk":        {r.swap(r.kiosk, r.ben, 0), connect.CodePermissionDenied},
		"yesterday":        {r.swap(r.parent, r.ben, -1), connect.CodeInvalidArgument},
		"tomorrow":         {r.swap(r.parent, r.ben, 1), connect.CodeInvalidArgument},
		"someone else":     {r.swap(r.parent, "nobody", 0), connect.CodeInvalidArgument},
		"another family":   {r.swap(withIdentity("stranger"), r.ben, 0), connect.CodePermissionDenied},
		"not taking turns": {newRotationFixture(t, 0).swapSelf(), connect.CodeInvalidArgument},
	} {
		if codeOf(tc.err) != tc.want {
			t.Errorf("%s: %v, want %v", what, tc.err, tc.want)
		}
	}
}

func (r rotationFixture) swapSelf() error { return r.swap(r.parent, r.ben, 0) }
