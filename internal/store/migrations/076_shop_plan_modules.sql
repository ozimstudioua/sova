-- Client plans made before their reseller got a plan (or a module) catch up.
UPDATE hosting_plans SET (php_memory_mb,php_workers,php_time,upload_mb,cpu_percent,memory_mb,ssh,ai,wordpress,analytics,speed,diskanalyzer,cloudflare,docker_apps,docker_memory_mb,traffic_gb) =
 (SELECT t.php_memory_mb,t.php_workers,t.php_time,t.upload_mb,t.cpu_percent,t.memory_mb,t.ssh,t.ai,t.wordpress,t.analytics,t.speed,t.diskanalyzer,t.cloudflare,t.docker_apps,t.docker_memory_mb,t.traffic_gb
  FROM billing_shops b JOIN hosting_plans t ON t.id=b.template WHERE b.id=hosting_plans.shop)
 WHERE shop IN (SELECT id FROM billing_shops WHERE removed=0 AND template IS NOT NULL);
