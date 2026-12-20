-- A plan kept by a SOVA Cluster controller: its key there. NULL: this server's own.
ALTER TABLE hosting_plans ADD COLUMN cluster TEXT;
CREATE UNIQUE INDEX hosting_plans_cluster ON hosting_plans(cluster) WHERE cluster IS NOT NULL;
