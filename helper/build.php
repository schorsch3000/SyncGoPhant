<?php

/*
 * Builds the single-file helper from src/ and bootstrap.php:
 *
 *   <?php + header
 *   declare(strict_types=1);
 *   namespace SyncGoPhant\Helper { all classes, parents first }
 *   namespace { bootstrap: rendered config block, then App::run() }
 *
 * Usage: php build.php [output]   (default: ../internal/helper/sgp.php,
 * which the Go code embeds)
 */

declare(strict_types=1);

const NS = 'SyncGoPhant\\Helper';

$dir = __DIR__;
$out = $argv[1] ?? $dir . '/../internal/helper/sgp.php';

/** @var array<string, array{code: string, deps: list<string>}> $units */
$units = [];
/** @var list<string> $uses */
$uses = [];
$files = glob($dir . '/src/*.php') ?: [];
sort($files);
foreach ($files as $file) {
    $code = (string) file_get_contents($file);
    $code = preg_replace('/^<\?php\s*/', '', $code) ?? $code;
    $code = preg_replace('/^declare\(strict_types=1\);\s*/m', '', $code) ?? $code;
    $ns = preg_quote(NS, '/');
    if (preg_match('/^namespace ' . $ns . ';\s*/m', $code) !== 1) {
        fwrite(STDERR, "$file: not in namespace " . NS . "\n");
        exit(1);
    }
    $code = preg_replace('/^namespace ' . $ns . ';\s*/m', '', $code) ?? $code;
    // Imports are collected for the namespace block.
    if (preg_match_all('/^use [^;(]+;/m', $code, $found) > 0) {
        foreach ($found[0] as $use) {
            if (!in_array($use, $uses, true)) {
                $uses[] = $use;
            }
        }
        $code = preg_replace('/^use [^;(]+;\s*/m', '', $code) ?? $code;
    }
    if (preg_match('/^(?:final |abstract )?(?:class|interface|trait) (\w+)(?: extends ([\w\\\\]+))?(?: implements ([\w\\\\, ]+))?/m', $code, $m) !== 1) {
        fwrite(STDERR, "$file: no class, interface or trait found\n");
        exit(1);
    }
    $name = $m[1];
    if ($name . '.php' !== basename($file)) {
        fwrite(STDERR, "$file: declares $name\n");
        exit(1);
    }
    $deps = [];
    foreach (array_filter([$m[2] ?? '', $m[3] ?? '']) as $list) {
        foreach (explode(',', $list) as $d) {
            $deps[] = trim($d);
        }
    }
    $units[$name] = ['code' => rtrim($code) . "\n", 'deps' => $deps];
}

// Parents and interfaces first (PHP needs them declared before the class
// when the file is compiled in one piece).
/** @var array<string, string> $sorted */
$sorted = [];
while (count($sorted) < count($units)) {
    $progress = false;
    foreach ($units as $name => $unit) {
        if (isset($sorted[$name])) {
            continue;
        }
        foreach ($unit['deps'] as $d) {
            if (isset($units[$d]) && !isset($sorted[$d])) {
                continue 2;
            }
        }
        $sorted[$name] = $unit['code'];
        $progress = true;
    }
    if (!$progress) {
        fwrite(STDERR, 'dependency cycle among: ' . implode(', ', array_diff(array_keys($units), array_keys($sorted))) . "\n");
        exit(1);
    }
}

$bootstrap = (string) file_get_contents($dir . '/bootstrap.php');
$bootstrap = preg_replace('/^<\?php\s*/', '', $bootstrap) ?? $bootstrap;

require $dir . '/src/Sgp.php';
$version = \SyncGoPhant\Helper\Sgp::VERSION;

sort($uses);

$result = "<?php\n"
    . "// SyncGoPhant helper $version, built from helper/ (do not edit; see doc/development.md).\n"
    . "// Compatible with PHP 7.4 and 8.x. Requires ext-openssl.\n"
    . "//\n"
    . "// All requests and responses are encrypted envelopes (AES-256-GCM, keys\n"
    . "// derived per request with HKDF-SHA256). Requests that don't decrypt get a 404.\n"
    . "// The configuration is at the end of this file.\n\n"
    . "declare(strict_types=1);\n\n"
    . 'namespace ' . NS . " {\n\n"
    . ($uses === [] ? '' : implode("\n", $uses) . "\n\n")
    . implode("\n", $sorted)
    . "\n}\n\n"
    . "namespace {\n\n"
    . rtrim($bootstrap) . "\n"
    . "}\n";

if (file_put_contents($out, $result) === false) {
    fwrite(STDERR, "cannot write $out\n");
    exit(1);
}
fwrite(STDERR, sprintf("built %s (%d classes, %d bytes)\n", $out, count($sorted), strlen($result)));
