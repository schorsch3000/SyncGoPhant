<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * File system helpers. Symlinks are never followed.
 */
final class Fs
{
    /**
     * Entry type from a stat result: d, f, l (symlink) or o (other).
     *
     * @param array<int|string, int> $st
     */
    public static function statType(array $st): string
    {
        $t = $st['mode'] & 0170000;
        if ($t === 0040000) {
            return 'd';
        }
        if ($t === 0100000) {
            return 'f';
        }
        if ($t === 0120000) {
            return 'l';
        }

        return 'o';
    }

    /**
     * The content hash of a symlink: 'l:' + sha1 of the target.
     */
    public static function linkHash(string $target): string
    {
        return 'l:' . sha1($target);
    }

    /**
     * What is at $abs now: '-' if nothing, 'dir' for a directory, the link
     * hash for a symlink, 'other' for anything else that isn't a regular
     * file, else the sha1.
     */
    public static function current(string $abs): string
    {
        clearstatcache(true, $abs);
        $st = @lstat($abs);
        if ($st === false) {
            return '-';
        }
        $t = self::statType($st);
        if ($t === 'd') {
            return 'dir';
        }
        if ($t === 'l') {
            $target = @readlink($abs);
            if ($target === false) {
                throw new HelperError('io', 'cannot read symlink');
            }

            return self::linkHash($target);
        }
        if ($t !== 'f') {
            return 'other';
        }
        $h = @sha1_file($abs);
        if ($h === false) {
            throw new HelperError('io', 'cannot read file');
        }

        return $h;
    }

    /**
     * Creates a temp file next to $abs.
     *
     * @return array{0: string, 1: resource}
     */
    public static function tmpFor(string $abs): array
    {
        for ($i = 0; $i < 5; ++$i) {
            $tmp = self::tmpName($abs);
            $fh = @fopen($tmp, 'xb');
            if ($fh !== false) {
                return [$tmp, $fh];
            }
        }
        throw new HelperError('io', 'cannot create temp file');
    }

    /**
     * Creates a symlink with a temporary name next to $abs.
     */
    public static function tmpLink(string $abs, string $target): string
    {
        if (!self::funcAvailable('symlink')) {
            throw new HelperError('unsupported', 'symlink() is not available on this server');
        }
        for ($i = 0; $i < 5; ++$i) {
            $tmp = self::tmpName($abs);
            if (@symlink($target, $tmp)) {
                return $tmp;
            }
        }
        throw new HelperError('io', 'cannot create symlink');
    }

    private static function tmpName(string $abs): string
    {
        return dirname($abs) . '/.' . basename($abs) . '.sgp-tmp-' . bin2hex(random_bytes(4));
    }

    /**
     * Removes a directory tree without following symlinks.
     */
    public static function rmtree(string $dir): void
    {
        foreach (self::names($dir) as $n) {
            $p = $dir . '/' . $n;
            if (is_dir($p) && !is_link($p)) {
                self::rmtree($p);
            } else {
                @unlink($p);
            }
        }
        @rmdir($dir);
    }

    /**
     * Directory entries without . and ..; [] if unreadable.
     *
     * @return list<string>
     */
    public static function names(string $dir): array
    {
        $names = @scandir($dir);
        if ($names === false) {
            return [];
        }

        return array_values(array_filter($names, static function (string $n): bool {
            return $n !== '.' && $n !== '..';
        }));
    }

    /**
     * Whether a function exists and isn't disabled.
     */
    public static function funcAvailable(string $name): bool
    {
        if (!function_exists($name)) {
            return false;
        }
        $disabled = array_map('trim', explode(',', (string) ini_get('disable_functions')));

        return !in_array($name, $disabled, true);
    }
}
