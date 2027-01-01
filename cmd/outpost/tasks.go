package main

// Task orchestration. A task goes:
//   planning (→ awaiting_answers → planning) → awaiting_approval → running
//   (subtasks on worker nodes) → testing ⇄ fixing → done
// and is a conversation (tasks_chat.go): a message after it finishes starts
// another round on the same project files.
// The planner is Claude, a model on OpenRouter, or a local model on a chosen
// node. Workers are the nodes that have a model loaded. A task's cloud spend is metered per call and
// the task pauses (paused_cap) before a call that would pass its cap.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"outpost/internal/store"
)

const (
	maxSubtasks     = 16 // the planner is asked for at most 12; a few more is not worth another call
	workerAttempts  = 3
	maxFixRounds    = 3
	testTimeout     = 10 * time.Minute
	inferTimeout    = 30 * time.Minute
	maxRepoFileSize = 1 << 20
)

type Plan struct {
	Title        string        `json:"title"`
	Summary      string        `json:"summary"`
	Language     string        `json:"language"`
	SetupCommand string        `json:"setup_command"`
	TestCommand  string        `json:"test_command"`
	BuildCommand string        `json:"build_command,omitempty"` // runs after the tests pass
	Artifacts    []string      `json:"artifacts,omitempty"`     // glob patterns (relative to the project root) of files the build produces
	Subtasks     []PlanSubtask `json:"subtasks"`
	Delete       []string      `json:"delete,omitempty"`      // files to remove this round (fileops.go)
	Rename       []PlanRename  `json:"rename,omitempty"`      // files to move this round
	Rewrite      []string      `json:"rewrite,omitempty"`     // existing files the request asks to write anew or make much shorter (tasks_losses.go)
	Note         string        `json:"note,omitempty"`        // a sentence or two to the user, shown with the plan
	Differs      []PlanDiff    `json:"differs,omitempty"`     // where the plan goes against the request (tasks_plancheck.go): workers, reviewers and fixers are told
	Assumptions  []Assumption  `json:"assumptions,omitempty"` // design choices the planner made instead of asking; the plan card lets the user change them
	// Visual checks (visual.go): what to screenshot after the work.
	PreviewPage    string `json:"preview_page,omitempty"`    // HTML file to render
	PreviewCommand string `json:"preview_command,omitempty"` // starts the app (Linux and macOS nodes)
	PreviewURL     string `json:"preview_url,omitempty"`     // where it listens, on the node
	Mockup         bool   `json:"mockup,omitempty"`          // variants to pick from, no real code yet
	TestEdited     bool   `json:"test_edited,omitempty"`     // a person changed the test command of this plan: it wins over the project's own
	SetupEdited    bool   `json:"setup_edited,omitempty"`    // the same for the setup command
	Fallback       bool   `json:"fallback,omitempty"`        // the planner failed; this is the one-step agent plan the controller made (tasks_plan.go)
}

// Assumption is one design choice the planner made on its own: the topic ("Storage"), what it picked, and the
// alternatives it considered, so the plan card can offer them in a dropdown.
type Assumption struct {
	Topic   string   `json:"topic"`
	Choice  string   `json:"choice"`
	Options []string `json:"options,omitempty"`
}

type PlanSubtask struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Files        []string `json:"files"`
	DependsOn    []string `json:"depends_on"`
	Instructions string   `json:"instructions"`
	Difficulty   string   `json:"difficulty,omitempty"` // easy | normal | hard
	Kind         string   `json:"kind,omitempty"`       // "" (write the files) or "investigate" (agent mode: read, search, run, report)
	Edits        bool     `json:"edits,omitempty"`      // an investigate step that may also change files (the single-agent fallback plan)
}

type SubtaskState struct {
	ID          string     `json:"id"`
	Status      string     `json:"status"` // pending | running | reviewing | done | failed
	Node        string     `json:"node,omitempty"`
	NodeName    string     `json:"node_name,omitempty"`
	JobIDs      []string   `json:"job_ids,omitempty"`
	Attempts    int        `json:"attempts"`
	Error       string     `json:"error,omitempty"`
	ByPlanner   bool       `json:"by_planner,omitempty"`
	TokPerSec   float64    `json:"tok_per_s,omitempty"`
	Reviewer    string     `json:"reviewer,omitempty"`      // node that reviewed it
	ReviewFix   bool       `json:"review_fixed,omitempty"`  // the reviewer changed the files
	ReviewNote  string     `json:"review_note,omitempty"`   // why the review was skipped or rejected
	Report      string     `json:"report,omitempty"`        // investigate subtasks: what the agent found
	AgentCalls  int        `json:"agent_calls,omitempty"`   // tool calls so far in agent mode
	Waiting     bool       `json:"waiting,omitempty"`       // the agent asked the user something
	Model       string     `json:"model,omitempty"`         // library model that wrote it (scorecard.go)
	Scored      bool       `json:"scored,omitempty"`        // already counted in the scorecard
	BestOf      string     `json:"best_of,omitempty"`       // best-of-N: which node's copy won and why
	BestOfN     int        `json:"best_of_n,omitempty"`     // best-of-N: how many versions were kept to compare (bestofn_compare.go)
	BestOfRound int        `json:"best_of_round,omitempty"` // the round folder that holds them
	Prefer      string     `json:"prefer,omitempty"`        // Redo: "strongest", "planner" or a node id (tasks_redo.go)
	RedoNote    string     `json:"redo_note,omitempty"`     // Redo: the user's note, added to the instructions
	Started     *time.Time `json:"started,omitempty"`
	Ended       *time.Time `json:"ended,omitempty"`
}

type TaskEvent struct {
	Time  time.Time `json:"time"`
	Level string    `json:"level"` // info | warn | error | cost
	Text  string    `json:"text"`
}

type Task struct {
	actMu      sync.Mutex // one action of a person at a time (taskact.go); taken before every other lock
	ID         string     `json:"id"`
	Owner      string     `json:"owner,omitempty"` // user id; empty (saved before 1.0.0) is the admin (users.go)
	Prompt     string     `json:"prompt"`
	Title      string     `json:"title"`
	Pinned     bool       `json:"pinned,omitempty"`      // kept above the other groups in the sidebar
	GroupID    string     `json:"group_id,omitempty"`    // sidebar group (groups.go)
	ResolvedAt *time.Time `json:"resolved_at,omitempty"` // marked resolved on the project page; see resolvedLocked
	KeepOpen   bool       `json:"keep_open,omitempty"`   // reopened by hand: the 24 h auto-resolve of successful tasks leaves it alone
	Status     string     `json:"status"`
	PausedFrom string     `json:"paused_from,omitempty"`
	// ProjectPaused: while interrupted, because its project is paused (project_pause.go).
	ProjectPaused bool             `json:"project_paused,omitempty"`
	CapKind       string           `json:"cap_kind,omitempty"`    // while paused_cap: "" = this task's cap, "monthly" = the monthly cap (spend.go), "project" = the project's (project_cap.go); "credit" or "down" = no cap: the paid service cannot be used (llm.Away)
	PausedWhy     string           `json:"paused_why,omitempty"`  // then: why it waits and what to do, for the person
	PausedSaid    string           `json:"paused_said,omitempty"` // what the person was told when it last stopped at a cap or for a restart
	Looked        bool             `json:"looked,omitempty"`      // the screenshots of the files as they are have been reviewed (visual.go)
	awaySaid      string           // the last such sentence notified, until a call works again
	awayNotes     map[int]awayNote // why each call waiting for such a service does (by its number in capWaiting)
	awayTries     int              // how often in a row the task has asked a service that was down
	Planner       string           `json:"planner"` // "claude", "openrouter" or "node:<id>"
	// AfterPlan: a paid planner makes only the plan; "auto" or "node:<id>" takes over once it is approved
	// (planner_handover.go). PlannedBy is who made the plan, after that.
	AfterPlan    string          `json:"after_plan,omitempty"`
	AutoPlanner  bool            `json:"auto_planner,omitempty"` // Auto chose Planner, not a person (namedWorkers)
	PlannedBy    string          `json:"planned_by,omitempty"`
	Review       bool            `json:"review"` // a second node reviews each subtask
	ClaudeModel  string          `json:"claude_model"`
	ORModel      string          `json:"openrouter_model,omitempty"`
	CapUSD       float64         `json:"cap_usd"`
	CostUSD      float64         `json:"cost_usd"`
	EstimateUSD  float64         `json:"estimate_usd"`
	ClaudeCalls  int             `json:"claude_calls"`
	ClaudeIn     int             `json:"claude_in"`
	ClaudeOut    int             `json:"claude_out"`
	ClaudeCacheR int             `json:"claude_cache_read"`
	ClaudeCacheW int             `json:"claude_cache_write"`
	Plan         *Plan           `json:"plan,omitempty"`
	Subtasks     []*SubtaskState `json:"subtasks"`
	Feedback     string          `json:"feedback,omitempty"`
	Events       []TaskEvent     `json:"events"`
	TestStatus   string          `json:"test_status"`             // "" | passed | failing | skipped
	CompileOnly  bool            `json:"compile_only,omitempty"`  // skipped: only compileCheck ran, and it succeeded
	TestsNotRun  bool            `json:"tests_not_run,omitempty"` // skipped: there was a command, and nothing could run it
	TestOutput   string          `json:"test_output,omitempty"`
	BeforeNote   string          `json:"before_note,omitempty"` // which tests failed before the task changed anything (tasks_before.go)
	FixNote      string          `json:"fix_note,omitempty"`    // what the last fix round said, while the tests still fail: a follow-up is told
	roundSaid    string          // the same of the round that is running
	testTook     time.Duration   // how long the last test run took; 0 before the first one
	TestRan      string          `json:"test_ran,omitempty"`     // the command of the last test run and the node it ran on
	BuildStatus  string          `json:"build_status,omitempty"` // "" | passed | failed | skipped
	BuildOutput  string          `json:"build_output,omitempty"`
	Artifacts    []Artifact      `json:"artifacts,omitempty"`
	Cleaned      *time.Time      `json:"cleaned,omitempty"` // old round copies (and maybe build outputs) removed by the clean-up
	FixRounds    int             `json:"fix_rounds"`
	// More than one try at round TryRound (tasks_tries.go). TryNow is the try whose unfinished files are in the folder, 0
	// for none; TryBest is the one whose files are, or belong, there. TestsEdited are tests that a later try corrected.
	Tries       []TaskTry `json:"tries,omitempty"`
	TryNow      int       `json:"try_now,omitempty"`
	TryBest     int       `json:"try_best,omitempty"`
	TryRound    int       `json:"try_round,omitempty"`
	TestsEdited []string  `json:"tests_edited,omitempty"`
	// TestsRewritten are test files a fix round left expecting something else than before it (tasks_exact.go).
	TestsRewritten []string `json:"tests_rewritten,omitempty"`
	CIFixes        int      `json:"ci_fixes,omitempty"` // fix attempts made after failing checks in CIRound (projects_ci.go)
	CIRound        int      `json:"ci_round,omitempty"`
	CIFixRun       int      `json:"ci_fix_run,omitempty"` // the round a CI fix runs for, until it ends (firstEnd)
	CITried        []string `json:"ci_tried,omitempty"`   // what the fix attempts of CIRound did (projects_ci_fix.go)
	ClashBase      string   `json:"clash_base,omitempty"` // the base commit its pull request was last asked about (projects_conflicts_later.go)
	CIStopped      string   `json:"ci_stopped,omitempty"` // the commit whose failing checks are no longer being fixed (handleCIMore)
	CIBack         *ciWatch `json:"ci_back,omitempty"`    // while a fix after failing checks has changed nothing yet: the watch to go back to (takeBackLocked)
	GitRetry       string   `json:"git_retry,omitempty"`  // "push" or "pull": what did not reach the git server (projects_git_retry.go)
	Pushing        bool     `json:"pushing,omitempty"`    // its commit is on the way to the git server; after a restart: it was cut off (endPushes)
	// Merging by itself (projects_finish.go).
	FinishOff       bool          `json:"finish_off,omitempty"`     // the person keeps this pull request
	FinishStopped   string        `json:"finish_stopped,omitempty"` // the commit Outpost stopped at
	ReviewOnly      int           `json:"review_only,omitempty"`    // the round whose pull request a person has reviewed alone: never merged meanwhile
	FinishUpdates   int           `json:"finish_updates,omitempty"` // times the base was merged in, in round FinishUpdatesIn
	FinishUpdatesIn int           `json:"finish_updates_in,omitempty"`
	MergedSHA       string        `json:"merged_sha,omitempty"` // the head of its pull request when it was merged; "" once a new one begins
	GitOthers       bool          `json:"git_others,omitempty"` // the branch has commits that others pushed to it
	BaseWatch       *ciWatch      `json:"base_watch,omitempty"` // it looks after the base branch since its merge, or stopped there (projects_finish_base.go)
	BaseFixes       int           `json:"base_fixes,omitempty"` // repairs of the base branch in a row; BaseFixIn is the round of the last one
	BaseFixIn       int           `json:"base_fix_in,omitempty"`
	BaseBefore      string        `json:"base_before,omitempty"` // the base branch's newest commit before the merge that needed the first of them
	FixFor          string        `json:"fix_for,omitempty"`     // what this round's pull request is for, when no person asked for the round
	SelfReview      *prReview     `json:"self_review,omitempty"` // how far it is with reading its own pull request (projects_finish_review.go)
	ChainHeld       int           `json:"chain_held,omitempty"`  // the round whose next saved task did not start only because its tests failed (chains.go)
	Error           string        `json:"error,omitempty"`
	ResultBytes     int64         `json:"result_bytes"`
	Created         time.Time     `json:"created"`
	Approved        *time.Time    `json:"approved,omitempty"`
	Ended           *time.Time    `json:"ended,omitempty"`
	Messages        []TaskMessage `json:"messages"`
	Round           int           `json:"round"`                  // 1 for the first request, +1 per follow-up
	Queued          []QueuedNote  `json:"queued,omitempty"`       // notes sent while the planner is answering, not yet given to it
	Steering        []string      `json:"steering,omitempty"`     // notes the user sent while this round ran
	Asked           bool          `json:"asked,omitempty"`        // the planner already asked questions this round
	Touched         []string      `json:"touched,omitempty"`      // files written this round
	Instructions    string        `json:"instructions,omitempty"` // standing rules copied from settings when the task was created
	ProjectID       string        `json:"project_id,omitempty"`   // "" = unfiled; see projects.go
	ChatID          string        `json:"chat_id,omitempty"`      // the conversation that started it (chat_project.go)
	Via             string        `json:"via,omitempty"`          // the messaging app it was started in (messaging.go)
	Seeded          bool          `json:"seeded,omitempty"`       // the repo started with files (project or attached zip)
	Attachments     []Attachment  `json:"attachments,omitempty"`
	Mockup          bool          `json:"mockup,omitempty"`         // plan 2 or 3 design variants first (visual.go)
	TestFirst       bool          `json:"test_first,omitempty"`     // the plan starts with a subtask that writes the tests (tasks_testfirst.go)
	MaxFix          int           `json:"max_fix_rounds,omitempty"` // fix rounds after failing tests; 0 = maxFixRounds
	TestMinutes     int           `json:"test_minutes,omitempty"`   // time limit for one test run; 0 = testTimeout
	// AutoResume: interrupted by a restart and waiting to resume on its own
	// (local planner only). Saved so a second restart keeps it, and shown in the
	// UI as "Resuming" instead of the Resume card.
	AutoResume bool `json:"auto_resume,omitempty"`
	// NodeLabel limits workers and reviewers to nodes with this label (labels.go).
	NodeLabel string `json:"node_label,omitempty"`
	// Unattended: a schedule started it, so the planner asks nothing and the
	// plan is approved on its own (templates.go). Template is the saved task.
	Unattended bool `json:"unattended,omitempty"`
	// LinkAnswered: the planner's questions were answered through a notification link (notify_actions.go), which
	// needs no sign-in, so the plan that follows never starts on its own.
	LinkAnswered bool `json:"link_answered,omitempty"`
	// KnownAnswered: the project chat answered the planner's questions for the owner (project_known.go).
	KnownAnswered bool `json:"known_answered,omitempty"`
	// MCPSteered: an MCP client answered the planner's questions or sent the task a message (answer_task). As
	// with LinkAnswered, no plan of this task starts on its own from then on: what such a client may start is
	// decided by "Let MCP approve plans", not by how the task began.
	MCPSteered bool   `json:"mcp_steered,omitempty"`
	Template   string `json:"template,omitempty"`
	// Chain lists the saved tasks that already ran in this chain, this task's own last (chains.go).
	Chain []string `json:"chain,omitempty"`
	// Declined: the agent wanted to run a command that was not approved, so the work may be incomplete;
	// a chain does not go on after such a task.
	Declined bool `json:"declined,omitempty"`
	// FromChat: the project conversation started it on the owner's behalf, so
	// its first plan starts on its own unless something needs the owner
	// (autoApproveHold in tasks_plan.go).
	FromChat bool `json:"from_chat,omitempty"`
	// SelfStarted: the round whose plan started like that, so that no person has seen it.
	SelfStarted int `json:"self_started,omitempty"`
	// Losses: files that lost most of what they had in the finished request, though nobody asked for it. Held: the result
	// is not committed because of them and waits for a person. LossOK: path to the version a person said yes to
	// (tasks_losses.go). Wanted: the same for a version that a person made (an edit by hand, an undo), until it is committed.
	Losses []FileLoss        `json:"losses,omitempty"`
	Cuts   []FileLoss        `json:"cuts,omitempty"` // the same, but asked for
	Held   bool              `json:"held,omitempty"`
	LossOK map[string]string `json:"loss_ok,omitempty"`
	Wanted map[string]string `json:"wanted,omitempty"`
	// Dropped: files from before this task that an agent deleted. One that was long counts as a loss, unlike what a plan deletes.
	Dropped []string `json:"dropped,omitempty"`
	// FileWait: its plan is ready, and another task of the project has the same files (projects_samefiles.go). FilesRound
	// is the round this task got its files for, FilesNow the round the person started without waiting, and PRFrom the
	// first round whose work is not merged yet.
	FileWait   *FileWait `json:"file_wait,omitempty"`
	FilesRound int       `json:"files_round,omitempty"`
	FilesNow   int       `json:"files_now,omitempty"`
	PRFrom     int       `json:"pr_from,omitempty"`
	// FilesWaited is the round whose copy is older than work it waited for, FileTold the waits the person was told of,
	// and PRDone the pull request of this task that was seen merged or closed, at PRDoneAt.
	FilesWaited int       `json:"files_waited,omitempty"`
	FileTold    []string  `json:"file_told,omitempty"`
	PRDone      string    `json:"pr_done,omitempty"`
	PRDoneAt    time.Time `json:"pr_done_at,omitzero"`
	// HoldReason: the plan waits for the owner for this reason even when it could start on its own (the
	// answer that asked for the task read web pages or other outside text; tasks_plan.go autoApproveHold).
	HoldReason string `json:"hold_reason,omitempty"`
	// PlanOnly: the owner asked the project chat for a plan, so the first plan waits for them (project_plan_only.go).
	// PlanMarked: only the model said so.
	PlanOnly   bool `json:"plan_only,omitempty"`
	PlanMarked bool `json:"plan_marked,omitempty"`
	// OpenAsk: why the first plan waits when it was started while the owner owed an answer (project_open_ask.go).
	// OpenAskPlans are the tasks whose plans it waits for, when that is why (project_open_ask_look.go).
	OpenAsk string `json:"open_ask,omitempty"`
	// OpenAskOf is the question instead (project_open_ask_answer.go).
	OpenAskPlans []string `json:"open_ask_plans,omitempty"`
	OpenAskOf    *heldAsk `json:"open_ask_of,omitempty"`
	// ReplacedBy is the task whose newer plan stopped this one (stopReplacedPlans).
	ReplacedBy string `json:"replaced_by,omitempty"`
	// Per-node models (tasks_models.go): load a best-fit model on each opted-in
	// node before work starts, and put the previous ones back afterwards unless
	// KeepModels. ModelSwaps is what was done, saved so a resume does not redo it.
	AutoModels bool        `json:"auto_models,omitempty"`
	KeepModels bool        `json:"keep_models,omitempty"`
	ModelCapGB float64     `json:"model_cap_gb,omitempty"` // download cap; 0 = defaultModelCapGB
	ModelSwaps []ModelSwap `json:"model_swaps,omitempty"`
	// SwapsOver: the task ended and none of ModelSwaps is on a node any more, so the next run picks again.
	SwapsOver bool `json:"swaps_over,omitempty"`
	// FileOpsFor is the approval (Approved) whose deletes and renames are done, in round FileOpsRound (fileops.go).
	FileOpsFor   *time.Time `json:"file_ops_for,omitempty"`
	FileOpsRound int        `json:"file_ops_round,omitempty"`
	// Stalled: no sign of life for stallAfter (tasks_stalled.go); memory only.
	Stalled          bool            `json:"-"`
	testedBefore     *beforeRun      // the tests on the unchanged files, while the task runs
	mayChangeNothing bool            // only old failures are left, so a fix round need not write
	beforeTold       string          // what the fix rounds are told about it
	appDown          bool            // the app did not start for its screenshots this round: tried again once the tests pass (testAndFix)
	thinkCuts        map[string]int  // per node: calls whose thinking was thrown away at its limit (nodeCall)
	toolTried        map[string]bool // versions of tools a node was asked to install for this task, and lines logged once (tool_needs.go); mu
	stallNote        time.Time       // time of the stall warning event, so it is not counted as life

	// A task with a branch and files of its own (projects_trees.go). GitBranch and GitBase never change; GitRound is the
	// last round its files were made or brought up to date for, 0 while there are none. PR is its open pull request.
	GitBranch string `json:"git_branch,omitempty"`
	GitBase   string `json:"git_base,omitempty"`
	GitRound  int    `json:"git_round,omitempty"`
	PR        string `json:"pr,omitempty"`
	// Removing the copy after the merge (projects_trees_tidy.go). TreeMerged is the pull request that was seen merged,
	// TreeSince when that was or when the files were last used since, TreeGone that they are removed.
	TreeMerged string    `json:"tree_merged,omitempty"`
	TreeSince  time.Time `json:"tree_since,omitzero"`
	TreeGone   bool      `json:"tree_gone,omitempty"`

	slot         chan struct{} // held while a run or a person changes the files of its own; made by taskSlot under mu
	stopMerged   func()        // ends the tests before a second push (pushWithBase), nil while there are none; mu
	holdsProject bool          // its run has the project's slot (execTask); mu
	projectWaits int           // runs of it that wait for the project before the attached files go in (placeStart); mu
	placeMu      sync.Mutex    // held while the attached files go into the project; taken with no other lock held

	saveTimer *time.Timer // pending delayed save (saveSoonLocked)
	treeMu    sync.Mutex  // the copy is being removed or made again; taken before gitMu and mu
	// Why the copy was last kept and when, and why it last did not come back; mu, memory only.
	treeKept, treeErr string
	treeKeptAt        time.Time
	zipMu             sync.Mutex // one result.zip at a time (taskResultZip); taken before mu
	// shared is sharedNames of the plan sharedOf; under mu, never changed.
	shared   map[string]bool
	sharedOf *Plan
	// handWarned: the hand-saved files an Undo was last refused for (handSavedErr); under mu, replaced, never changed.
	handWarned map[string]handWarning
	mu         sync.Mutex
	fixAid     fixAid // while a fix of failing checks runs (projects_ci_fix.go)
	dir        string
	repo       string // working files; the project's repo for a project task, else <dir>/repo
	cancel     context.CancelFunc
	// runStarted is when the current run began (startTask, or the end of a
	// cost-cap pause). The unattended time limit counts from here, not from
	// Created, so a follow-up on an old task gets its own time.
	runStarted time.Time
	resume     chan struct{}
	// Model calls of this task that wait at a spending cap (pauseForCap), by the number each got when it began to wait;
	// capSeq is the last number given, capWokenTo the last one a Resume is meant for. mu.
	capWaiting map[int]string // the cap each waits at: "" the task's own, "monthly"
	capSeq     int
	capWokenTo int
	done       chan struct{} // closed when the goroutine started by startTask has ended
	work       chan struct{} // closed when the last executeTask of this task and the subtasks it started have ended
	deleted    bool          // set by retire: saves become no-ops so a dying goroutine cannot recreate the folder

	asks      map[string]chan string // agent questions waiting for an answer, by message id
	quietRuns testWaits              // test runs under way, which may be silent (tasks_stalled.go); mu, memory only
	kept      map[string]*keptAsk    // questions whose agent's conversation is saved, so that they outlive a restart (agent_keep.go)
	goOn      bool                   // the next startTask goes on with this run's work: open questions stay
	// testsWere are the tests as they were before the fix round under way (rewrittenTests), kept with its question.
	testsWere map[string]string
	act       []ActStep // what the test-and-fix phase is doing now (tasks_activity.go), memory only
}

func (c *Controller) tasksDir() string { return filepath.Join(c.dataDir, "tasks") }

func (t *Task) repoDir() string {
	if t.repo != "" {
		return t.repo
	}
	return filepath.Join(t.dir, "repo")
}

// saveLocked writes task.json now (safely, keeping the previous save as
// task.json.bak); t.mu must be held.
func (t *Task) saveLocked() { _ = t.saveErrLocked() }

// saveErrLocked is saveLocked for a caller that must not go on unless the save is on disk.
func (t *Task) saveErrLocked() error {
	defer taskLive.changed(t.ID)
	if t.saveTimer != nil {
		t.saveTimer.Stop()
		t.saveTimer = nil
	}
	if t.deleted {
		return nil
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		log.Printf("task %s: save failed, keeping the last saved copy: %v", t.ID, explainErr(err))
		return err
	}
	// Its own folder is made again when it is missing (a project task made before #665 never got one). A deleted task
	// never gets here (t.deleted, under t.mu, which the delete takes before it removes the folder), so that is safe.
	return keepFile("task "+t.ID, filepath.Join(t.dir, "task.json"), b, 0o600, keepInFolder)
}

// retire marks the task deleted, stops it and waits a few seconds for its goroutine to end, so
// that nothing saves into the folder after the caller removes it. A stuck goroutine does not
// block the delete: its saves are already no-ops. Only attached files on their way into the project are waited for to
// the end: the folder has the originals to put back (placeFiles looks at deleted after every file).
func (t *Task) retire() {
	t.mu.Lock()
	t.deleted = true
	if t.saveTimer != nil {
		t.saveTimer.Stop()
		t.saveTimer = nil
	}
	if t.cancel != nil {
		t.cancel()
	}
	t.stopMergedTestsLocked()
	t.mu.Unlock()
	if t.dir != "" {
		forgetUnsaved(t.dir)
	}
	t.waitStopped()
	t.placeMu.Lock()
	defer t.placeMu.Unlock()
	if rels, err := t.startFiles(); t.ProjectID != "" && err == nil && len(rels) > 0 && len(readManifest(t.roundDir(0)).Files) > 0 {
		// A restart cut the placing short and no run went on with it.
		if err := t.unplace(errTaskDeleted); err != errTaskDeleted {
			log.Printf("task %s was deleted: %v", t.ID, err)
		}
	}
}

// waitStopped waits, up to retireWait, for the task's goroutine to end.
func (t *Task) waitStopped() {
	t.mu.Lock()
	done := t.done
	t.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(retireWait):
		}
	}
}

const retireWait = 5 * time.Second

// saveSoonLocked saves within saveDelay, merging the saves of a burst of log
// lines into one write; t.mu must be held. State changes use saveLocked.
func (t *Task) saveSoonLocked() {
	if !asyncStateWrites.get() || controllerClosing.Load() { // tests save in place: a timer would write into a folder that is being removed; after the last flush on exit it may never fire
		t.saveLocked()
		return
	}
	taskLive.changed(t.ID)
	if t.saveTimer != nil {
		return
	}
	t.saveTimer = time.AfterFunc(saveDelay, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.saveTimer != nil {
			t.saveTimer = nil
			t.saveLocked()
		}
	})
}

// flush writes a pending delayed save now (used on shutdown).
func (t *Task) flush() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.saveTimer != nil {
		t.saveLocked()
	}
}

const saveDelay = 250 * time.Millisecond

// damagedDir holds task folders whose task.json could not be read.
const damagedDir = "_damaged"

func (c *Controller) quarantineTask(dir, name string) (string, error) {
	root := filepath.Join(c.tasksDir(), damagedDir)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(root, name+"-"+time.Now().Format("20060102-150405"))
	return dst, os.Rename(dir, dst)
}

func (t *Task) logf(level, format string, a ...any) {
	t.mu.Lock()
	t.Events = append(t.Events, TaskEvent{Time: time.Now(), Level: level, Text: fmt.Sprintf(format, a...)})
	if len(t.Events) > 400 {
		t.Events = t.Events[len(t.Events)-400:]
	}
	t.saveSoonLocked()
	t.mu.Unlock()
}

func (t *Task) setStatus(s string) {
	t.mu.Lock()
	t.Status = s
	if s != "interrupted" {
		t.ProjectPaused = false
	}
	if s == "done" || s == "failed" || s == "cancelled" {
		now := time.Now()
		t.Ended = &now
		t.closeKeptLocked()
	}
	t.saveLocked()
	t.mu.Unlock()
}

func (c *Controller) loadTasks() {
	c.tasks = map[string]*Task{}
	entries, _ := os.ReadDir(c.tasksDir())
	var stopped []*Task // by this start, and waiting for a click on Resume
	for _, e := range entries {
		if !e.IsDir() || e.Name() == damagedDir || beingRemoved(e.Name()) {
			continue
		}
		dir := filepath.Join(c.tasksDir(), e.Name())
		t := &Task{}
		usedBak, err := readWithBackup(filepath.Join(dir, "task.json"), func(b []byte) error {
			*t = Task{}
			if err := json.Unmarshal(b, t); err != nil {
				return err
			}
			if t.ID != e.Name() {
				return fmt.Errorf("task id %q does not match its folder", t.ID)
			}
			return nil
		})
		if errors.Is(err, os.ErrNotExist) {
			// Neither task.json nor its copy was ever there, or both are gone already: the controller was cut off while
			// it made this task, before it told anybody about it, or while it deleted one. Nothing was lost, so there
			// is nothing to warn about; what lies in the folder is kept all the same.
			if dst, merr := c.quarantineTask(dir, e.Name()); merr == nil {
				log.Printf("task %s was being made or deleted when the controller was cut off; what was left of it is in %s", e.Name(), dst)
			}
			continue
		}
		if err != nil {
			// Never drop a task silently: move it aside and say so.
			if dst, merr := c.quarantineTask(dir, e.Name()); merr == nil {
				c.noteRecovered(fmt.Sprintf("Task %s could not be read (%v). Its folder was moved to %s.", e.Name(), err, dst))
			} else {
				c.noteRecovered(fmt.Sprintf("Task %s could not be read (%v) and could not be moved aside (%v).", e.Name(), err, merr))
			}
			continue
		}
		if usedBak {
			c.noteRecovered(fmt.Sprintf("Task %q: task.json was damaged; loaded the previous save, so the last few events may be missing.", firstNonEmpty(t.Title, t.ID)))
		}
		t.dir = dir
		store.FinishSwap(t.artifactsDir())
		t.FileWait = nil // the run that waited is gone; the next one looks again
		if p := c.projects[t.ProjectID]; p != nil {
			if t.GitBranch == "" {
				t.repo = p.repoDir()
			}
		} else {
			t.ProjectID = "" // its project is gone; the task keeps its conversation only
		}
		t.loadKept()
		// asked: it goes on with the answer, not before.
		asked := t.waitsForAnswerLocked()
		switch t.Status { // a fix after failing checks that changed nothing yet starts again from its watch (resumeCIWatches)
		case "queued", "fixing", "interrupted":
			if t.takeBackLocked() != nil {
				t.saveLocked()
			}
		}
		switch t.Status {
		case "queued", "planning", "running", "testing", "building", "fixing", "paused_cap":
			t.PausedFrom = t.Status
			t.Status = "interrupted"
			t.settleSubtasksLocked()
			msg := restartStopped
			t.AutoResume = autoResumeEligible(t) && !c.settings.AutoResumeOff && !asked
			asked = asked && t.PausedFrom != "paused_cap"
			if asked {
				msg = restartAsked
			}
			if t.AutoResume {
				msg = "The controller restarted while this task was active. It resumes on its own once a node with a loaded model is back."
			}
			if t.PausedWhy != "" { // the card is gone with the run; the thread keeps why it waited
				msg += " Before that it was paused: " + t.PausedWhy
				t.PausedWhy = ""
			} else if t.PausedFrom == "paused_cap" && t.PausedSaid != "" {
				msg += " Before that: " + t.PausedSaid // Resume alone would stop at the same cap
			}
			// A task that waited at a cap keeps its own Resume.
			if p := c.projects[t.ProjectID]; p != nil && p.paused.Load() && t.PausedFrom != "paused_cap" {
				t.ProjectPaused, t.AutoResume = true, false
				msg = "The controller restarted. The project is paused, so this task goes on when the project is resumed."
			}
			t.Events = append(t.Events, TaskEvent{Time: time.Now(), Level: "warn", Text: msg})
			if t.PausedSaid = ""; !t.AutoResume && !t.ProjectPaused {
				t.PausedSaid = msg
				if !asked || t.tellAskLocked() { // else the question itself was told when it was asked
					stopped = append(stopped, t)
				}
			}
			t.saveLocked()
		case "interrupted":
			// A restart between a Resume and the task's own start left it marked: it is an interrupted task.
			if p := c.projects[t.ProjectID]; t.ProjectPaused && (p == nil || !p.paused.Load()) {
				t.ProjectPaused = false
				t.AutoResume = autoResumeEligible(t) && !c.settings.AutoResumeOff && !asked
				t.saveLocked()
			}
			// Interrupted by an earlier restart and still waiting: keep waiting
			// only if it may resume on its own.
			if t.AutoResume && (!autoResumeEligible(t) || c.settings.AutoResumeOff) {
				t.AutoResume, t.PausedSaid = false, restartStopped
				stopped = append(stopped, t)
				t.saveLocked()
			}
		default:
			t.AutoResume = false
			// Stopped or failed with subtasks under way, and saved like that (tasks_rerun.go).
			if taskEnded(t.Status) && t.settleSubtasksLocked() {
				t.saveLocked()
			}
		}
		if err := t.backToBest(); err != nil { // cut off in a further try; the next run tries this again
			log.Printf("task %s: %v", t.ID, explainErr(err))
		}
		for _, s := range t.Subtasks {
			s.Waiting = false
		}
		t.migrateMessages()
		c.tasks[t.ID] = t
	}
	c.stoppedAtStart = stopped
}

const restartStopped = "The controller restarted while this task was active. Click Resume to continue where it stopped."
