<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Advisory locks: purely informational, sgp warns and holds back pushes.
 */
final class Locks
{
    /**
     * @return array<string, array{u: string, t: int, m: string}>
     */
    public static function read(Paths $paths): array
    {
        $out = [];
        foreach (GuardedFile::readJson($paths->data . '/locks.php') as $rel => $l) {
            if (!is_array($l) || !is_string($l['u'] ?? null)) {
                continue;
            }
            $t = $l['t'] ?? 0;
            $m = $l['m'] ?? '';
            $out[(string) $rel] = ['u' => $l['u'], 't' => is_int($t) ? $t : 0, 'm' => is_string($m) ? $m : ''];
        }

        return $out;
    }

    /**
     * @param array<string, array{u: string, t: int, m: string}> $locks
     */
    public static function write(Paths $paths, array $locks): void
    {
        GuardedFile::write($paths->data . '/locks.php', Json::encode((object) $locks));
    }
}
