package deployments

import (
	"context"

	"github.com/google/uuid"
)

// LogsTail returns the last tail log lines (ascending order) for a deployment.
func (s *Service) LogsTail(ctx context.Context, depID, actorID uuid.UUID, stream string, tail int) ([]LogEntry, error) {
	if err := s.authorizeRead(ctx, depID, actorID); err != nil {
		return nil, err
	}
	if tail < 1 || tail > 2000 {
		tail = 200
	}
	q := `SELECT id, stream, message, created_at FROM deployment_logs WHERE deployment_id = $1`
	args := []any{depID}
	if stream != "" {
		args = append(args, stream)
		q += ` AND stream = $2`
	}
	q += ` ORDER BY id DESC LIMIT ` + itoaInt(tail)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LogEntry{}
	for rows.Next() {
		var l LogEntry
		if err := rows.Scan(&l.ID, &l.Stream, &l.Message, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func itoaInt(n int) string {
	if n <= 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
