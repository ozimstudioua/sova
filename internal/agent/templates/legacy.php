<?php
// Managed by SOVA: functions PHP 7 removed, for sites written for PHP 5.
// Loaded before each script of a site that has "old PHP code" turned on.
// The mysql_* functions run on mysqli; ereg* on preg. Nothing here is
// defined when PHP still has its own.

// PHP 8.1 made mysqli throw on every failed query; code of the PHP 5 days
// checks for false instead (and mysql_* here run on mysqli), so a missing
// table would stop the whole page. As before 8.1: no exceptions.
if (extension_loaded('mysqli')) {
    mysqli_report(MYSQLI_REPORT_OFF);
}

if (!function_exists('mysql_connect') && extension_loaded('mysqli')) {
    define('MYSQL_ASSOC', MYSQLI_ASSOC);
    define('MYSQL_NUM', MYSQLI_NUM);
    define('MYSQL_BOTH', MYSQLI_BOTH);
    define('MYSQL_CLIENT_COMPRESS', MYSQLI_CLIENT_COMPRESS);
    define('MYSQL_CLIENT_SSL', MYSQLI_CLIENT_SSL);
    define('MYSQL_CLIENT_INTERACTIVE', MYSQLI_CLIENT_INTERACTIVE);
    define('MYSQL_CLIENT_IGNORE_SPACE', MYSQLI_CLIENT_IGNORE_SPACE);

    // As the old extension: the last link opened is the default.
    $GLOBALS['__sova_mysql_link'] = null;

    function __sova_mysql_link($link = null)
    {
        if ($link instanceof mysqli) {
            return $link;
        }
        if ($GLOBALS['__sova_mysql_link'] instanceof mysqli) {
            return $GLOBALS['__sova_mysql_link'];
        }
        // The old extension connected with the defaults when asked first.
        return mysql_connect();
    }

    function mysql_connect($server = null, $username = null, $password = null, $new_link = false, $client_flags = 0)
    {
        $server = $server !== null ? $server : ini_get('mysql.default_host');
        $username = $username !== null ? $username : ini_get('mysql.default_user');
        $password = $password !== null ? $password : ini_get('mysql.default_password');
        $host = $server ?: 'localhost';
        $port = null;
        $socket = null;
        if (strpos($host, ':/') !== false || (strlen($host) && $host[0] === ':')) {
            list($host, $socket) = explode(':', $host, 2);
            $host = $host ?: 'localhost';
        } elseif (preg_match('/^(.+):(\d+)$/', $host, $m)) {
            $host = $m[1];
            $port = (int) $m[2];
        }
        if (!$new_link && $GLOBALS['__sova_mysql_link'] instanceof mysqli) {
            return $GLOBALS['__sova_mysql_link'];
        }
        $link = mysqli_init();
        if (!@mysqli_real_connect($link, $host, (string) $username, (string) $password, '', $port, $socket, $client_flags)) {
            trigger_error('mysql_connect(): ' . mysqli_connect_error(), E_USER_WARNING);
            $GLOBALS['__sova_mysql_connect_error'] = array(mysqli_connect_errno(), mysqli_connect_error());
            return false;
        }
        $GLOBALS['__sova_mysql_link'] = $link;
        return $link;
    }

    function mysql_pconnect($server = null, $username = null, $password = null, $client_flags = 0)
    {
        return mysql_connect($server, $username, $password, false, $client_flags);
    }

    function mysql_select_db($database_name, $link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_select_db($l, $database_name) : false;
    }

    function mysql_query($query, $link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_query($l, $query) : false;
    }

    function mysql_unbuffered_query($query, $link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_query($l, $query, MYSQLI_USE_RESULT) : false;
    }

    function mysql_db_query($database, $query, $link = null)
    {
        return mysql_select_db($database, $link) ? mysql_query($query, $link) : false;
    }

    function mysql_fetch_array($result, $result_type = MYSQL_BOTH)
    {
        if (!($result instanceof mysqli_result)) {
            return false;
        }
        $row = mysqli_fetch_array($result, $result_type);
        return $row === null ? false : $row;
    }

    function mysql_fetch_assoc($result)
    {
        return mysql_fetch_array($result, MYSQL_ASSOC);
    }

    function mysql_fetch_row($result)
    {
        return mysql_fetch_array($result, MYSQL_NUM);
    }

    function mysql_fetch_object($result, $class_name = 'stdClass', $params = array())
    {
        if (!($result instanceof mysqli_result)) {
            return false;
        }
        $row = $params ? mysqli_fetch_object($result, $class_name, $params) : mysqli_fetch_object($result, $class_name);
        return $row === null ? false : $row;
    }

    function mysql_fetch_lengths($result)
    {
        return $result instanceof mysqli_result ? mysqli_fetch_lengths($result) : false;
    }

    function mysql_num_rows($result)
    {
        return $result instanceof mysqli_result ? mysqli_num_rows($result) : false;
    }

    function mysql_num_fields($result)
    {
        return $result instanceof mysqli_result ? mysqli_num_fields($result) : false;
    }

    function mysql_result($result, $row, $field = 0)
    {
        if (!($result instanceof mysqli_result) || !mysqli_data_seek($result, $row)) {
            return false;
        }
        $r = mysqli_fetch_array($result, MYSQLI_BOTH);
        if ($r === null) {
            return false;
        }
        if (is_string($field) && strpos($field, '.') !== false && !array_key_exists($field, $r)) {
            $field = substr($field, strrpos($field, '.') + 1);
        }
        return array_key_exists($field, $r) ? $r[$field] : false;
    }

    function mysql_data_seek($result, $row_number)
    {
        return $result instanceof mysqli_result ? mysqli_data_seek($result, $row_number) : false;
    }

    function mysql_free_result($result)
    {
        if ($result instanceof mysqli_result) {
            mysqli_free_result($result);
            return true;
        }
        return false;
    }

    function mysql_field_name($result, $field_offset)
    {
        $f = $result instanceof mysqli_result ? mysqli_fetch_field_direct($result, $field_offset) : false;
        return $f ? $f->name : false;
    }

    function mysql_field_table($result, $field_offset)
    {
        $f = $result instanceof mysqli_result ? mysqli_fetch_field_direct($result, $field_offset) : false;
        return $f ? $f->table : false;
    }

    function mysql_field_len($result, $field_offset)
    {
        $f = $result instanceof mysqli_result ? mysqli_fetch_field_direct($result, $field_offset) : false;
        return $f ? $f->length : false;
    }

    function mysql_field_type($result, $field_offset)
    {
        static $types = array(
            1 => 'int', 2 => 'int', 3 => 'int', 8 => 'int', 9 => 'int', 16 => 'int',
            4 => 'real', 5 => 'real', 246 => 'real', 0 => 'real',
            7 => 'timestamp', 10 => 'date', 11 => 'time', 12 => 'datetime', 13 => 'year',
            252 => 'blob', 253 => 'string', 254 => 'string', 247 => 'string', 248 => 'string', 6 => 'null',
        );
        $f = $result instanceof mysqli_result ? mysqli_fetch_field_direct($result, $field_offset) : false;
        if (!$f) {
            return false;
        }
        return isset($types[$f->type]) ? $types[$f->type] : 'unknown';
    }

    function mysql_field_flags($result, $field_offset)
    {
        $f = $result instanceof mysqli_result ? mysqli_fetch_field_direct($result, $field_offset) : false;
        if (!$f) {
            return false;
        }
        $flags = array();
        foreach (array(1 => 'not_null', 2 => 'primary_key', 4 => 'unique_key', 8 => 'multiple_key', 16 => 'blob', 32 => 'unsigned', 64 => 'zerofill', 128 => 'binary', 256 => 'enum', 512 => 'auto_increment', 1024 => 'timestamp', 2048 => 'set') as $bit => $name) {
            if ($f->flags & $bit) {
                $flags[] = $name;
            }
        }
        return implode(' ', $flags);
    }

    function mysql_fetch_field($result, $field_offset = null)
    {
        if (!($result instanceof mysqli_result)) {
            return false;
        }
        if ($field_offset !== null) {
            mysqli_field_seek($result, $field_offset);
        }
        $f = mysqli_fetch_field($result);
        if (!$f) {
            return false;
        }
        $o = new stdClass();
        $o->name = $f->name;
        $o->table = $f->table;
        $o->def = '';
        $o->max_length = $f->max_length;
        $o->not_null = $f->flags & 1 ? 1 : 0;
        $o->primary_key = $f->flags & 2 ? 1 : 0;
        $o->unique_key = $f->flags & 4 ? 1 : 0;
        $o->multiple_key = $f->flags & 8 ? 1 : 0;
        $o->numeric = in_array($f->type, array(0, 1, 2, 3, 4, 5, 8, 9, 246), true) ? 1 : 0;
        $o->blob = $f->flags & 16 ? 1 : 0;
        $o->type = mysql_field_type($result, $field_offset === null ? 0 : $field_offset);
        $o->unsigned = $f->flags & 32 ? 1 : 0;
        $o->zerofill = $f->flags & 64 ? 1 : 0;
        return $o;
    }

    function mysql_affected_rows($link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_affected_rows($l) : -1;
    }

    function mysql_insert_id($link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_insert_id($l) : false;
    }

    function mysql_error($link = null)
    {
        if (!($link instanceof mysqli) && !($GLOBALS['__sova_mysql_link'] instanceof mysqli)) {
            return isset($GLOBALS['__sova_mysql_connect_error']) ? $GLOBALS['__sova_mysql_connect_error'][1] : '';
        }
        return mysqli_error(__sova_mysql_link($link));
    }

    function mysql_errno($link = null)
    {
        if (!($link instanceof mysqli) && !($GLOBALS['__sova_mysql_link'] instanceof mysqli)) {
            return isset($GLOBALS['__sova_mysql_connect_error']) ? $GLOBALS['__sova_mysql_connect_error'][0] : 0;
        }
        return mysqli_errno(__sova_mysql_link($link));
    }

    function mysql_real_escape_string($unescaped_string, $link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_real_escape_string($l, (string) $unescaped_string) : false;
    }

    function mysql_escape_string($unescaped_string)
    {
        return mysql_real_escape_string($unescaped_string);
    }

    function mysql_set_charset($charset, $link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_set_charset($l, $charset) : false;
    }

    function mysql_client_encoding($link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_character_set_name($l) : false;
    }

    function mysql_ping($link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_ping($l) : false;
    }

    function mysql_close($link = null)
    {
        $l = $link instanceof mysqli ? $link : $GLOBALS['__sova_mysql_link'];
        if (!($l instanceof mysqli)) {
            return false;
        }
        if ($l === $GLOBALS['__sova_mysql_link']) {
            $GLOBALS['__sova_mysql_link'] = null;
        }
        return mysqli_close($l);
    }

    function mysql_get_server_info($link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_get_server_info($l) : false;
    }

    function mysql_get_host_info($link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_get_host_info($l) : false;
    }

    function mysql_get_proto_info($link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_get_proto_info($l) : false;
    }

    function mysql_get_client_info()
    {
        return mysqli_get_client_info();
    }

    function mysql_info($link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_info($l) : false;
    }

    function mysql_stat($link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_stat($l) : false;
    }

    function mysql_thread_id($link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_thread_id($l) : false;
    }

    function mysql_list_dbs($link = null)
    {
        return mysql_query('SHOW DATABASES', $link);
    }

    function mysql_list_tables($database, $link = null)
    {
        $l = __sova_mysql_link($link);
        return $l ? mysqli_query($l, 'SHOW TABLES FROM `' . str_replace('`', '``', $database) . '`') : false;
    }

    function mysql_db_name($result, $row, $field = 0)
    {
        return mysql_result($result, $row, $field);
    }

    function mysql_tablename($result, $row)
    {
        return mysql_result($result, $row, 0);
    }
}

if (!function_exists('ereg')) {
    function __sova_ereg_pattern($pattern, $flags = '')
    {
        // A delimiter no pattern holds: slashes in it stay as written.
        return "\x01" . $pattern . "\x01" . $flags;
    }

    function ereg($pattern, $string, &$regs = null)
    {
        $r = preg_match(__sova_ereg_pattern($pattern), (string) $string, $regs);
        return $r ? max(1, strlen($regs[0])) : false;
    }

    function eregi($pattern, $string, &$regs = null)
    {
        $r = preg_match(__sova_ereg_pattern($pattern, 'i'), (string) $string, $regs);
        return $r ? max(1, strlen($regs[0])) : false;
    }

    function ereg_replace($pattern, $replacement, $string)
    {
        $replacement = preg_replace('/\\\\(\d)/', '\$$1', $replacement);
        return preg_replace(__sova_ereg_pattern($pattern), $replacement, (string) $string);
    }

    function eregi_replace($pattern, $replacement, $string)
    {
        $replacement = preg_replace('/\\\\(\d)/', '\$$1', $replacement);
        return preg_replace(__sova_ereg_pattern($pattern, 'i'), $replacement, (string) $string);
    }

    function split($pattern, $string, $limit = -1)
    {
        return preg_split(__sova_ereg_pattern($pattern), (string) $string, $limit);
    }

    function spliti($pattern, $string, $limit = -1)
    {
        return preg_split(__sova_ereg_pattern($pattern, 'i'), (string) $string, $limit);
    }

    function sql_regcase($string)
    {
        $out = '';
        foreach (str_split((string) $string) as $c) {
            $out .= ctype_alpha($c) ? '[' . strtoupper($c) . strtolower($c) . ']' : $c;
        }
        return $out;
    }
}
