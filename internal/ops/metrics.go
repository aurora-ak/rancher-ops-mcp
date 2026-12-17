package ops

// Metrics receives low-cardinality observability events from ops services.
type Metrics interface {
	RecordClusterResult(status Status)
	RecordPolicyDenial()
	SetActiveClusters(count int)
}

func recordActiveClusters(metrics Metrics, count int) {
	if metrics != nil {
		metrics.SetActiveClusters(count)
	}
}

func recordPolicyDenial(metrics Metrics) {
	if metrics != nil {
		metrics.RecordPolicyDenial()
	}
}

func recordIssues(metrics Metrics, issues []Issue) {
	if metrics == nil {
		return
	}
	for _, issue := range issues {
		metrics.RecordClusterResult(issue.Status)
	}
}
