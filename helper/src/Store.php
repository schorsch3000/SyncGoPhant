<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Replaces files with compare-and-swap under the commit lock.
 */
final class Store
{
    private Paths $paths;

    private Trash $trash;

    private Journal $journal;

    public function __construct(Paths $paths, Trash $trash, Journal $journal)
    {
        $this->paths = $paths;
        $this->trash = $trash;
        $this->journal = $journal;
    }

    /**
     * Atomically replaces $rel with $tmp (a file or a symlink) if the current
     * content matches $expect ('-' = absent, '*' = any file or link, else a
     * hash). Modes are only carried over between files: chmod would follow a
     * symlink.
     *
     * @return array<string, mixed> result for the client
     */
    public function commit(string $rel, string $abs, string $tmp, string $expect, string $newHash): array
    {
        $extra = [];
        $lock = new FileLock($this->paths, 'commit');
        try {
            $cur = Fs::current($abs);
            $ok = $expect === '*' ? ($cur !== 'dir' && $cur !== 'other') : $cur === $expect;
            if (!$ok) {
                @unlink($tmp);

                return ['status' => 'conflict', 'current' => $cur];
            }
            if ($cur !== '-') {
                $this->trash->store($abs, $rel);
                if (is_link($abs)) {
                    $extra['ok'] = (string) @readlink($abs);
                } elseif (!is_link($tmp)) {
                    $perms = fileperms($abs);
                    if ($perms !== false) {
                        @chmod($tmp, $perms & 0777);
                    }
                }
            }
            if (!@rename($tmp, $abs)) {
                @unlink($tmp);
                throw new HelperError('io', 'cannot rename into place');
            }
        } finally {
            $lock->release();
        }
        clearstatcache(true, $abs);
        $st = lstat($abs);
        if ($st === false) {
            throw new HelperError('io', 'file vanished after writing');
        }
        if (Fs::statType($st) === 'l') {
            $extra['nk'] = (string) @readlink($abs);
        }
        $this->journal->append('put', $rel, $cur, $newHash, $extra);

        return ['status' => 'ok', 'size' => $st['size'], 'mtime' => $st['mtime'], 'mode' => sprintf('%04o', $st['mode'] & 0777)];
    }

    /**
     * Creates or replaces $rel with a symlink to $target.
     *
     * @return array<string, mixed>
     */
    public function putLink(string $rel, string $target, string $expect, string $want): array
    {
        try {
            if ($expect === '' || $want === '') {
                throw new HelperError('protocol', 'missing SGP.expect or SGP.sha1');
            }
            if ($target === '' || strpos($target, "\0") !== false) {
                throw new HelperError('protocol', 'invalid symlink target');
            }
            if (Fs::linkHash($target) !== $want) {
                throw new HelperError('integrity', 'hash mismatch after upload');
            }
            $abs = $this->paths->safe($rel);
            $this->paths->mkdirParents($rel);
            $tmp = Fs::tmpLink($abs, $target);
            $r = $this->commit($rel, $abs, $tmp, $expect, $want);
            $r['path'] = $rel;
            $r['hash'] = $want;

            return $r;
        } catch (HelperError $err) {
            return self::failure($rel, $err);
        }
    }

    /**
     * A per-path error result.
     *
     * @return array<string, mixed>
     */
    public static function failure(string $rel, HelperError $err): array
    {
        return [
            'path' => $rel,
            'status' => $err->codeName === 'conflict' ? 'conflict' : 'error',
            'code' => $err->codeName,
            'error' => $err->getMessage(),
        ];
    }
}
