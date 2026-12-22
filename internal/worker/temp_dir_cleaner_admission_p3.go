package worker

import "github.com/javinizer/javinizer-go/internal/models"

// AdmissionProbe holds a job's EXCLUSIVE admission lease for the duration of its removal decision and deletion; (nil, false) means another operation holds or queues on the lease and the directory must be skipped.
type AdmissionProbe func(jobID string) (release func(), ok bool)

// WithAdmissionProbe installs the lease prober consulted before any per-job removal decision.
func WithAdmissionProbe(probe AdmissionProbe) func(*TempDirCleaner) {
	return func(c *TempDirCleaner) { c.admissionProbe = probe }
}

func (s *JobStore) admissionBusy(jobID string) (release func(), ok bool) {
	s.mu.RLock()
	job, ok := s.jobs[models.JobID(jobID)]
	s.mu.RUnlock()
	if !ok || job == nil || job.admission == nil {
		return func() {}, true
	}
	return job.admission.TryAdmitExclusive()
}
