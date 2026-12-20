<?php

// The constants of the rendered config block (see bootstrap.php), for
// static analysis and tests.

if (!defined('SGP_KEYS')) {
    /** @var array<string, string> */
    define('SGP_KEYS', ['k1' => base64_encode(str_repeat('k', 32))]);
    define('SGP_ROOT', '');
    define('SGP_DATA_DIR', '.sgp-data');
    define('SGP_ALLOW_HTTP', false);
    /** @var list<string> */
    define('SGP_ALLOW_IPS', []);
}
