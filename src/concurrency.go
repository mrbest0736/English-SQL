// Package esql – concurrency.go
// Structured Concurrency for English-SQL.
//
// The nursery pattern guarantees that all concurrently spawned tasks complete
// (or are cancelled) before control leaves the concurrent block.  This is
// safer than fire-and-forget goroutines / pthreads because:
//
//   - All children finish before the parent continues.
//   - If any child fails (non-zero return), remaining children are cancelled.
//   - An optional wall-clock timeout cancels all children when exceeded.
//
// Syntax
//
//	Basic nursery:
//	  concurrently
//	      run task "fetch A"
//	      run task "fetch B"
//	      run task "process"
//	  done
//
//	With cancellation timeout:
//	  concurrently with timeout 30 seconds
//	      run task "slow query"
//	      run task "backup"
//	  done
//
//	Collecting results into variables (each task stores into a named var):
//	  concurrently
//	      run task "fetch users" storing result into users
//	      run task "fetch orders" storing result into orders
//	  done
//	  print users
//	  print orders
//
// AST
//
//	NodeConcurrently – new node kind (registered below).
//	  SVal       = timeout expression (empty = no timeout)
//	  NVal       = timeout seconds (0 = no timeout)
//	  Children   = list of NodeRunTask (or NodeBlock containing RunTasks)
//
// The checker (CheckStructuredConcurrency) validates:
//   - No uncovered writes to the same variable from two concurrent branches.
//   - Timeout value is positive.
//   - All child statements are RunTask nodes (direct tasks only, no nesting).
//
// The analyser (DetectConcurrentRaces) reports variables written by more than
// one branch of the same nursery—this is a data-race warning.
package esql

import (
	"fmt"
)

// -----------------------------------------------------------------------
// Checker
// -----------------------------------------------------------------------

// CheckStructuredConcurrency validates all NodeConcurrently nodes in the AST.
func CheckStructuredConcurrency(root *Node) []Diagnostic {
	if root == nil {
		return nil
	}
	var diags []Diagnostic
	var walk func(n *Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		if n.Kind == NodeConcurrently {
			diags = append(diags, checkNursery(n)...)
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	return diags
}

// checkNursery validates a single nursery node.
func checkNursery(n *Node) []Diagnostic {
	var diags []Diagnostic

	// Validate timeout.
	if n.NVal < 0 {
		diags = append(diags, Diagnostic{
			Severity: DiagError,
			Line:     n.Line,
			Col:      n.Col,
			Message:  "concurrently: timeout must be a positive number of seconds",
		})
	}

	// Validate children are RunTask nodes.
	for _, child := range n.Children {
		if child == nil {
			continue
		}
		if child.Kind != NodeRunTask && child.Kind != NodeBlock {
			diags = append(diags, Diagnostic{
				Severity: DiagWarning,
				Line:     child.Line,
				Col:      child.Col,
				Message: fmt.Sprintf(
					"concurrently: only 'run task' statements are supported inside a nursery; got %s",
					child.Kind),
			})
		}
	}

	// Race detection.
	diags = append(diags, DetectConcurrentRaces(n)...)

	return diags
}

// DetectConcurrentRaces reports variables written by more than one child of a
// NodeConcurrently block.  Writes are identified as NodeSetVar assignments.
func DetectConcurrentRaces(nursery *Node) []Diagnostic {
	var diags []Diagnostic

	// Collect written variables per child branch.
	// Key: variable name, Value: line of first write.
	firstWrite := map[string]int{}

	for _, child := range nursery.Children {
		written := collectWrites(child)
		for name, line := range written {
			if prev, conflict := firstWrite[name]; conflict {
				diags = append(diags, Diagnostic{
					Severity: DiagWarning,
					Line:     line,
					Col:      0,
					Message: fmt.Sprintf(
						"potential race: variable %q is written by concurrent tasks (first write L%d)",
						name, prev),
				})
			} else {
				firstWrite[name] = line
			}
		}
	}

	return diags
}

// collectWrites returns all variable names written inside n.
func collectWrites(n *Node) map[string]int {
	writes := map[string]int{}
	if n == nil {
		return writes
	}
	var walk func(node *Node)
	walk = func(node *Node) {
		if node == nil {
			return
		}
		if node.Kind == NodeSetVar {
			writes[node.SVal] = node.Line
		}
		for _, c := range node.Children {
			walk(c)
		}
	}
	walk(n)
	return writes
}

// -----------------------------------------------------------------------
// Concurrency analysis over the whole AST
// -----------------------------------------------------------------------

// ConcurrencyReport summarises all concurrency usage in a program.
type ConcurrencyReport struct {
	NurseryCount   int
	TotalBranches  int
	MaxBranches    int          // maximum parallel branches in any single nursery
	TimedNurseries int          // nurseries with a timeout
	Races          []Diagnostic // detected race warnings
}

// AnalyseConcurrency returns a full concurrency report for the AST.
func AnalyseConcurrency(root *Node) ConcurrencyReport {
	var rep ConcurrencyReport
	var walk func(n *Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		if n.Kind == NodeConcurrently {
			rep.NurseryCount++
			branches := len(n.Children)
			rep.TotalBranches += branches
			if branches > rep.MaxBranches {
				rep.MaxBranches = branches
			}
			if n.NVal > 0 {
				rep.TimedNurseries++
			}
			rep.Races = append(rep.Races, DetectConcurrentRaces(n)...)
		}
		// Also count existing NodeParallel.
		if n.Kind == NodeParallel {
			rep.NurseryCount++
			branches := len(n.Children)
			rep.TotalBranches += branches
			if branches > rep.MaxBranches {
				rep.MaxBranches = branches
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	return rep
}

// -----------------------------------------------------------------------
// C runtime support (emitted as part of the runtime header)
// -----------------------------------------------------------------------

// NurseryCHeader returns the C snippet for nursery support, which is
// appended to the generated runtime header block.
// Uses POSIX pthreads; on Windows the emitter wraps in _beginthreadex.
func NurseryCHeader() string {
	return `
/* ---- structured-concurrency nursery (generated) ---- */
#if defined(_WIN32)
#  include <windows.h>
#  define ESQL_THREAD_T HANDLE
#  define ESQL_THREAD_CREATE(t, fn, arg) \
     ((t) = (HANDLE)_beginthreadex(NULL, 0, (fn), (arg), 0, NULL), (t) != NULL ? 0 : -1)
#  define ESQL_THREAD_JOIN(t)  WaitForSingleObject((t), INFINITE); CloseHandle(t)
#  define ESQL_THREAD_JOIN_TIMEOUT(t, ms) \
     (WaitForSingleObject((t), (DWORD)(ms)) == WAIT_TIMEOUT)
#else
#  include <pthread.h>
#  define ESQL_THREAD_T pthread_t
#  define ESQL_THREAD_CREATE(t, fn, arg)  pthread_create(&(t), NULL, (fn), (arg))
#  define ESQL_THREAD_JOIN(t)             pthread_join((t), NULL)
#  define ESQL_THREAD_JOIN_TIMEOUT(t, ms) esql_thread_join_timeout_(&(t), (ms))
static int esql_thread_join_timeout_(pthread_t *t, long ms) {
    struct timespec ts;
    clock_gettime(CLOCK_REALTIME, &ts);
    ts.tv_sec  += ms / 1000;
    ts.tv_nsec += (ms % 1000) * 1000000L;
    if (ts.tv_nsec >= 1000000000L) { ts.tv_sec++; ts.tv_nsec -= 1000000000L; }
    return pthread_timedjoin_np(*t, NULL, &ts) == ETIMEDOUT;
}
#endif

typedef struct esql_nursery_ {
    ESQL_THREAD_T *threads;
    int            count;
    int            capacity;
    volatile int   cancel; /* set to 1 to request cancellation */
} esql_nursery_t;

static void esql_nursery_init(esql_nursery_t *n, int cap) {
    n->threads   = (ESQL_THREAD_T *)calloc((size_t)cap, sizeof(ESQL_THREAD_T));
    n->count     = 0;
    n->capacity  = cap;
    n->cancel    = 0;
}

static void esql_nursery_wait(esql_nursery_t *n, long timeout_ms) {
    for (int i = 0; i < n->count; i++) {
        if (timeout_ms > 0) {
            if (ESQL_THREAD_JOIN_TIMEOUT(n->threads[i], timeout_ms)) {
                n->cancel = 1; /* timeout: signal remaining to cancel */
            }
        } else {
            ESQL_THREAD_JOIN(n->threads[i]);
        }
    }
    free(n->threads);
    n->threads = NULL;
    n->count   = 0;
}
/* ---------------------------------------------------- */
`
}
