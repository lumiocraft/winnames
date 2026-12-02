package spec

// WeightedLeader returns the index of the scenario whose workload the
// weighted scenarios share, or -1 when no scenario has a weight.
func WeightedLeader(t *Test) int {
	for i, sc := range t.Scenarios {
		if sc.Weight > 0 {
			return i
		}
	}
	return -1
}

// IsWeightedFollower is true for a weighted scenario that uses the leader's workload.
func IsWeightedFollower(t *Test, i int) bool {
	l := WeightedLeader(t)
	return l >= 0 && i != l && t.Scenarios[i].Weight > 0
}
