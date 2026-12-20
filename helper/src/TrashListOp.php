<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Lists trash entries under `prefix` as JSON lines: id, p (path), s (size).
 */
final class TrashListOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $prefix = $p->str('prefix');
        $c->paths->check($prefix);
        $base = $c->paths->data . '/trash';
        $glen = strlen(Sgp::GUARD);
        $out->header(['ok' => true]);
        foreach (Fs::names($base) as $id) {
            if (preg_match(Sgp::TRASH_ID, $id) !== 1) {
                continue;
            }
            $stack = [''];
            while ($stack !== []) {
                $sub = array_pop($stack);
                $dir = $base . '/' . $id . ($sub === '' ? '' : '/' . $sub);
                foreach (Fs::names($dir) as $n) {
                    $rel = $sub === '' ? $n : $sub . '/' . $n;
                    if (is_dir($dir . '/' . $n)) {
                        $stack[] = $rel;
                        continue;
                    }
                    if (substr($rel, -4) !== '.php') {
                        continue;
                    }
                    $rel = substr($rel, 0, -4);
                    if ($prefix !== '' && $rel !== $prefix && strpos($rel, $prefix . '/') !== 0) {
                        continue;
                    }
                    $size = max(0, (int) filesize($dir . '/' . $n) - $glen);
                    $out->write(Json::encode(['id' => $id, 'p' => $rel, 's' => $size]) . "\n");
                }
            }
        }
        $out->close();
    }
}
