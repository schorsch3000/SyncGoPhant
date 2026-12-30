<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Lists the tree as gzip-able JSON lines: p (path), t (f/d/l/o, e =
 * unreadable), m (mtime), o (mode), and for files s (size) and h (sha1), for
 * symlinks k (target), s and h (link hash). With `githash`, files also get g
 * (git's blob id, computed only when asked). Several prefixes may be given
 * (watch mode lists just the changed paths), excluded directories are not
 * walked, and the work can be split into shards by crc32 of the path.
 */
final class ManifestOp implements Operation
{
    private int $shard = 0;

    private int $shards = 1;

    private Sealer $out;

    private HashCache $cache;

    /** Also report git's blob ids (g), for sgp snapshot. */
    private bool $git = false;

    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $paths = $c->paths;
        $prefixes = $p->has('prefixes') ? $p->strings('prefixes') : [$p->str('prefix')];
        $shard = $p->int('shard');
        $shards = max(1, $p->int('shards', 1));
        $exclude = [];
        foreach ($p->strings('exclude') as $e) {
            $paths->check($e);
            $exclude[$e] = true;
        }
        foreach ($prefixes as $prefix) {
            $paths->check($prefix);
        }
        $this->shard = $shard;
        $this->shards = $shards;
        $inShard = function (string $rel): bool {
            return $this->inShard($rel);
        };
        $under = static function (string $rel) use ($prefixes, $exclude): bool {
            $in = false;
            foreach ($prefixes as $prefix) {
                if ($prefix === '' || $rel === $prefix || strpos($rel, $prefix . '/') === 0) {
                    $in = true;
                    break;
                }
            }
            if (!$in) {
                return false;
            }
            foreach (array_keys($exclude) as $e) {
                if ($rel === $e || strpos($rel, $e . '/') === 0) {
                    return false;
                }
            }

            return true;
        };

        $this->git = $p->bool('githash');
        $cache = new HashCache($paths);
        $this->out = $out;
        $this->cache = $cache;
        $out->header(['ok' => true]);
        if ($p->bool('gzip')) {
            $out->gzip(2);
        }

        foreach ($prefixes as $prefix) {
            $abs = $paths->abs($prefix);
            $st = @lstat($abs);
            if ($st === false || $paths->isReserved($abs) || isset($exclude[$prefix])) {
                continue;
            }
            $t = Fs::statType($st);
            $this->emit($prefix, $abs, $st, $t);
            if ($t !== 'd') {
                continue;
            }
            $stack = [$prefix];
            while ($stack !== []) {
                $dirRel = array_pop($stack);
                $dirAbs = $paths->abs($dirRel);
                foreach (Fs::names($dirAbs) as $n) {
                    $rel = $dirRel === '' ? $n : $dirRel . '/' . $n;
                    $a = $dirAbs . '/' . $n;
                    if (isset($exclude[$rel]) || $paths->isReserved($a) || strpos($n, '.sgp-tmp-') !== false) {
                        continue;
                    }
                    $s = @lstat($a);
                    if ($s === false) {
                        continue;
                    }
                    $t = Fs::statType($s);
                    if ($t === 'd') {
                        $stack[] = $rel;
                    }
                    $this->emit($rel, $a, $s, $t);
                }
            }
        }
        $cache->save(static function (string $rel) use ($under, $inShard): bool {
            return $under($rel) && $inShard($rel);
        });
        $out->close();
    }

    private function inShard(string $rel): bool
    {
        return $this->shards <= 1 || ((int) sprintf('%u', crc32($rel))) % $this->shards === $this->shard;
    }

    /**
     * @param array<int|string, int> $st
     */
    private function emit(string $rel, string $abs, array $st, string $t): void
    {
        if ($rel === '' || !$this->inShard($rel)) {
            return;
        }
        $e = ['p' => $rel, 't' => $t, 'm' => $st['mtime'], 'o' => sprintf('%04o', $st['mode'] & 07777)];
        if ($t === 'f') {
            $h = $this->cache->hash($rel, $abs, $st, $this->git);
            if ($h === null) {
                $e['t'] = 'e';
            } else {
                $e['s'] = $st['size'];
                $e['h'] = $h[0];
                if ($h[1] !== null) {
                    $e['g'] = $h[1];
                }
            }
        } elseif ($t === 'l') {
            $target = @readlink($abs);
            if ($target === false) {
                $e['t'] = 'e';
            } else {
                $e['k'] = $target;
                $e['s'] = strlen($target);
                $e['h'] = Fs::linkHash($target);
            }
        }
        $this->out->write(Json::encode($e) . "\n");
    }
}
