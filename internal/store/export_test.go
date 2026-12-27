package store

import "context"

// Look has c say that it runs and look at the others, as Run does in turn.
func (c *Replicas) Look() error {
	if err := c.db.Do(func(ctx context.Context, q Conn) error { return c.say(ctx, q) }); err != nil {
		return err
	}
	c.compare()
	return nil
}
