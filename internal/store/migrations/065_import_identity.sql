-- Preserve in-flight work on upgrade. Finished legacy rows have no reliable identity.
UPDATE tasks AS t SET params = json_set(params, '$.gen', (
    SELECT gen FROM databases d WHERE d.created_at <= t.created_at AND d.id = json_extract(t.params, '$.db')
      AND d.engine = json_extract(t.params, '$.engine') AND d.name = json_extract(t.params, '$.name')
)) WHERE kind = 'dbimport.run' AND status IN ('queued','running');
