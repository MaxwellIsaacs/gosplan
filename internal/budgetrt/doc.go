// Package budgetrt is the budget gate: it implements reconcile.Budget over
// internal/state and the pure decisions of internal/budget
// (OPERATION_VITTLES spec.md §4, §18). Task 3.a fills this package; until
// then it is empty and nothing builds a gate, so the reconciler keeps
// master's behaviour.
package budgetrt
