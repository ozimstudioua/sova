-- What one database user of the plan's clients may take: connections at a
-- time and seconds a query. 0: no limit.
ALTER TABLE hosting_plans ADD COLUMN db_connections INTEGER NOT NULL DEFAULT 0;
ALTER TABLE hosting_plans ADD COLUMN db_seconds INTEGER NOT NULL DEFAULT 0;
-- A shop plan's own limits, under those of its reseller plan. What a shop
-- plan already has below them is kept as its own.
ALTER TABLE hosting_plans ADD COLUMN own_limits TEXT NOT NULL DEFAULT '{}';
UPDATE hosting_plans SET own_limits = (
    SELECT json_object(
        'cpu_percent',   iif(p.cpu_percent   > 0 AND (coalesce(t.cpu_percent, 0)   = 0 OR p.cpu_percent   < t.cpu_percent),   p.cpu_percent, 0),
        'memory_mb',     iif(p.memory_mb     > 0 AND (coalesce(t.memory_mb, 0)     = 0 OR p.memory_mb     < t.memory_mb),     p.memory_mb, 0),
        'php_memory_mb', iif(p.php_memory_mb > 0 AND (coalesce(t.php_memory_mb, 0) = 0 OR p.php_memory_mb < t.php_memory_mb), p.php_memory_mb, 0),
        'php_workers',   iif(p.php_workers   > 0 AND (coalesce(t.php_workers, 0)   = 0 OR p.php_workers   < t.php_workers),   p.php_workers, 0),
        'php_time',      iif(p.php_time      > 0 AND (coalesce(t.php_time, 0)      = 0 OR p.php_time      < t.php_time),      p.php_time, 0),
        'upload_mb',     iif(p.upload_mb     > 0 AND (coalesce(t.upload_mb, 0)     = 0 OR p.upload_mb     < t.upload_mb),     p.upload_mb, 0))
    FROM hosting_plans p LEFT JOIN billing_shops b ON b.id = p.shop LEFT JOIN hosting_plans t ON t.id = b.template
    WHERE p.id = hosting_plans.id)
WHERE shop IS NOT NULL;
