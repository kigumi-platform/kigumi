package store

import (
	"context"
	"crypto/sha256"
	"slices"
	"strings"
)

// limitsBatch is how many callers one statement updates.
const limitsBatch = 1000

// SpendLimits takes what callers spent of the token buckets of kind, which
// refill perSecond up to burst, and answers what each has left over all
// replicas. That is below zero, by at most burst, when replicas together let
// through more than there was.
func (d *DB) SpendLimits(kind string, perSecond, burst float64, spent map[string]float64) (left map[string]float64, err error) {
	left = make(map[string]float64, len(spent))
	names := make(map[string]string, len(spent))
	keys := make([][]byte, 0, len(spent))
	for k := range spent {
		sum := sha256.Sum256([]byte(k))
		h := sum[:16]
		names[string(h)] = k
		keys = append(keys, h)
	}
	// In one order, so replicas that update the same callers do not deadlock.
	slices.SortFunc(keys, func(a, b []byte) int { return strings.Compare(string(a), string(b)) })
	for batch := range slices.Chunk(keys, limitsBatch) {
		n := make([]float64, len(batch))
		for i, h := range batch {
			n[i] = min(spent[names[string(h)]], 2*burst)
		}
		err := d.Do(func(ctx context.Context, q Conn) error {
			rows, err := q.Query(ctx, `INSERT INTO rate_limits AS l (kind, key, tokens, at)
				SELECT $1, k, $4::float8 - n, now() FROM unnest($2::bytea[], $3::float8[]) AS x (k, n) ORDER BY k
				ON CONFLICT (kind, key) DO UPDATE SET at = greatest(l.at, now()), tokens = greatest(-$4::float8,
					least($4::float8, l.tokens + greatest(0, extract(epoch FROM now() - l.at)::float8) * $5::float8) - ($4::float8 - excluded.tokens))
				RETURNING key, tokens`, kind, batch, n, burst, perSecond)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var h []byte
				var t float64
				if err := rows.Scan(&h, &t); err != nil {
					return err
				}
				left[names[string(h)]] = t
			}
			return rows.Err()
		})
		if err != nil {
			return nil, err
		}
	}
	return left, nil
}

// ForgetLimits removes the buckets of kind that are full again: their
// callers are as if never seen.
func (d *DB) ForgetLimits(kind string, perSecond, burst float64) error {
	return d.Do(func(ctx context.Context, q Conn) error {
		_, err := q.Exec(ctx, `DELETE FROM rate_limits WHERE kind = $1 AND at < now() - make_interval(secs => $2)`, kind, 2*burst/perSecond+1)
		return err
	})
}
