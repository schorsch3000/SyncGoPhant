<?php

// Entry point of the built helper (appended after all classes by build.php).

// ---- configuration (rendered by `sgp helper render`) ----
//SGP_CONFIG_BEGIN
const SGP_KEYS = ['k1' => 'REPLACE_WITH_BASE64_SECRET'];
const SGP_ROOT = '';                  // '' = directory of this file
const SGP_DATA_DIR = '.sgp-data';     // relative to this file's directory, or absolute
const SGP_ALLOW_HTTP = false;         // allow plain HTTP (testing only)
const SGP_ALLOW_IPS = [];             // empty = any
//SGP_CONFIG_END
// ---- end of configuration ----

error_reporting(E_ALL);
ini_set('display_errors', '0');

\SyncGoPhant\Helper\App::run(\SyncGoPhant\Helper\Config::fromConstants(__FILE__));
