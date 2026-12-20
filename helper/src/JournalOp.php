<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Journal entries as JSON lines: the latest one per path for `paths`, or all
 * entries since `since` under `prefix` (at most `limit`, newest last).
 */
final class JournalOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $entries = $c->journal->entries();
        $out->header(['ok' => true]);
        if ($p->has('paths')) {
            $want = array_fill_keys($p->strings('paths'), true);
            $latest = [];
            foreach ($entries as $e) {
                $path = $e['p'] ?? null;
                if (is_string($path) && isset($want[$path])) {
                    $latest[$path] = $e;
                }
            }
            $entries = array_values($latest);
        } else {
            $since = $p->int('since');
            $prefix = $p->str('prefix');
            $sel = [];
            foreach ($entries as $e) {
                $path = $e['p'] ?? null;
                $time = $e['t'] ?? null;
                if (!is_string($path) || !is_int($time)) {
                    continue;
                }
                if ($time >= $since && ($prefix === '' || $path === $prefix || strpos($path, $prefix . '/') === 0)) {
                    $sel[] = $e;
                }
            }
            $entries = array_slice($sel, -max(1, $p->int('limit', 1000)));
        }
        foreach ($entries as $e) {
            $out->write(Json::encode($e) . "\n");
        }
        $out->close();
    }
}
