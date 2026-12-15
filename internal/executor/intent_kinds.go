package executor

import (
	"context"
)

// intentKindCache lets the runner find pending deliveries without decoding
// every retained intent descriptor on every turn. A ToolLoop model intent
// carries the whole transcript, so the old full decode made each turn cost
// O(total retained intent bytes) and a run trend toward cubic time
// (CX-20261215-1).
//
// The cache is disposable discovery state, never authority: it records only
// the kind of each intent, which a committed descriptor never changes. Every
// read lists the intents table again, so an intent that appears or disappears
// is seen at once. An entry is reused only while the row's identity columns,
// source revision and descriptor length are unchanged; otherwise the
// descriptor is decoded and validated again. A change to the schema, or a
// commit by another connection (data_version), drops the whole cache. Settlement
// state is never cached: pendingDeliveriesOf rereads it on every turn. Open
// still replays and validates every descriptor.
type intentKindCache struct {
	stamp   intentKindStamp
	entries map[string]intentKindEntry
	decoded uint64 // descriptors decoded, for tests
}
type intentKindStamp struct{ mainSchema, tempSchema, dataVersion int64 }
type intentKindEntry struct {
	subject                    string
	generation, sequence       int64
	ordinal                    int
	revision, descriptorLength int64
	kind                       string
}

func readIntentKindStamp(ctx context.Context, q queryer) (v intentKindStamp, err error) {
	err = q.QueryRowContext(ctx, "PRAGMA main.schema_version").Scan(&v.mainSchema)
	if err == nil {
		err = q.QueryRowContext(ctx, "PRAGMA temp.schema_version").Scan(&v.tempSchema)
	}
	if err == nil {
		err = q.QueryRowContext(ctx, "PRAGMA main.data_version").Scan(&v.dataVersion)
	}
	return
}

// read returns the kind of every retained intent, keyed by intent id.
func (c *intentKindCache) read(ctx context.Context, q queryer) (map[string]string, error) {
	stamp, err := readIntentKindStamp(ctx, q)
	if err != nil {
		return nil, err
	}
	if c.entries == nil || stamp != c.stamp {
		c.entries = map[string]intentKindEntry{}
		c.stamp = stamp
	}
	rows, err := q.QueryContext(ctx, "SELECT id,subject,generation,sequence,ordinal,source_revision,length(descriptor) FROM intents")
	if err != nil {
		return nil, err
	}
	kinds := map[string]string{}
	listed := map[string]intentKindEntry{}
	var stale []string
	for rows.Next() {
		var id string
		var e intentKindEntry
		if err = rows.Scan(&id, &e.subject, &e.generation, &e.sequence, &e.ordinal, &e.revision, &e.descriptorLength); err != nil {
			rows.Close()
			return nil, err
		}
		listed[id] = e
		if old, ok := c.entries[id]; ok {
			e.kind = old.kind
			if old == e {
				kinds[id] = old.kind
				continue
			}
		}
		stale = append(stale, id)
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for id := range c.entries {
		if _, ok := listed[id]; !ok {
			delete(c.entries, id)
		}
	}
	for _, id := range stale {
		var raw []byte
		if err = q.QueryRowContext(ctx, "SELECT descriptor FROM intents WHERE id=?", id).Scan(&raw); err != nil {
			delete(c.entries, id)
			return nil, err
		}
		stored := int64(len(raw))
		if raw, err = loadDocument(ctx, q, intentDoc(id), raw); err != nil {
			delete(c.entries, id)
			return nil, err
		}
		c.decoded++
		var intent Intent
		if err = decode(raw, &intent); err != nil {
			delete(c.entries, id)
			return nil, corrupt("intent JSON: %v", err)
		}
		e := listed[id]
		if intent.ID != id || intent.Run != (RunID{e.subject, e.generation}) || intent.Sequence != e.sequence || intent.Ordinal != e.ordinal || stored != e.descriptorLength {
			delete(c.entries, id)
			return nil, corrupt("intent identity")
		}
		e.kind = intent.Kind
		c.entries[id] = e
		kinds[id] = intent.Kind
	}
	return kinds, nil
}
