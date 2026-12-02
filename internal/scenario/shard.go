package scenario

import "fmt"

// Shard keeps every count-th row starting at index, so workers of a cluster
// each take a disjoint part of a queue feeder. Other strategies are left alone.
func (f *DataFeeder) Shard(index, count int) error {
	if f.strategy != "queue" || count <= 1 {
		return nil
	}
	var mine []map[string]string
	for i := index; i < len(f.rows); i += count {
		mine = append(mine, f.rows[i])
	}
	if len(mine) == 0 {
		return fmt.Errorf("a queue feeder has %d rows for %d workers", len(f.rows), count)
	}
	f.rows = mine
	return nil
}
