package ops

import (
	"errors"
	"sync"
	"time"
)

var (
	// ErrPlanNotFound means no plan with the requested ID exists.
	ErrPlanNotFound = errors.New("change plan not found")
	// ErrPlanExpired means the plan exceeded its lifetime.
	ErrPlanExpired = errors.New("change plan has expired")
	// ErrPlanInProgress means another apply is currently using the plan.
	ErrPlanInProgress = errors.New("change plan is already being applied")
)

// PlanStore keeps short-lived plans in process memory only.
type PlanStore struct {
	mu    sync.Mutex
	plans map[string]InternalPlanRecord
	ttl   time.Duration
	now   func() time.Time
}

// NewPlanStore creates an in-memory plan store.
func NewPlanStore(ttl time.Duration) *PlanStore {
	return &PlanStore{
		plans: make(map[string]InternalPlanRecord),
		ttl:   NewPlanTTL(ttl),
		now:   time.Now,
	}
}

// Put stores a plan and prunes expired entries.
func (s *PlanStore) Put(record InternalPlanRecord) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for id, existing := range s.plans {
		if expiresAt(existing.Result.ExpiresAt).Before(now) {
			delete(s.plans, id)
		}
	}
	s.plans[record.Result.PlanID] = record
}

// Claim returns a plan and marks it in-progress until Release or Delete.
func (s *PlanStore) Claim(planID string) (PlanSnapshot, error) {
	if s == nil {
		return PlanSnapshot{}, ErrPlanNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.plans[planID]
	if !ok {
		return PlanSnapshot{}, ErrPlanNotFound
	}
	if expiresAt(record.Result.ExpiresAt).Before(s.now()) {
		delete(s.plans, planID)
		return PlanSnapshot{}, ErrPlanExpired
	}
	if record.InProgress {
		return PlanSnapshot{}, ErrPlanInProgress
	}
	record.InProgress = true
	s.plans[planID] = record
	return PlanSnapshot{
		Result:       clonePlanResult(record.Result),
		Owner:        record.Owner,
		PatchJSON:    append([]byte(nil), record.PatchJSON...),
		OriginalHash: record.OriginalHash,
		TargetHash:   record.TargetHash,
	}, nil
}

// Release makes a claimed plan available again after a failed apply.
func (s *PlanStore) Release(planID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.plans[planID]
	if !ok {
		return
	}
	record.InProgress = false
	s.plans[planID] = record
}

// Delete removes a successfully applied plan.
func (s *PlanStore) Delete(planID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.plans, planID)
}

func expiresAt(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339, value)
	return parsed
}

func clonePlanResult(result ChangePlanResult) ChangePlanResult {
	result.Warnings = append([]string(nil), result.Warnings...)
	result.Patch = append([]PatchOperation(nil), result.Patch...)
	return result
}
