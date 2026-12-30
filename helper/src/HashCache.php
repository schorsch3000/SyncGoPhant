<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Remembers file hashes by (size, mtime, ctime, inode), so the manifest
 * doesn't rehash unchanged files.
 */
final class HashCache
{
    private Paths $paths;

    /** @var array<mixed> */
    private array $entries;

    /** @var array<string, list<int|string>> */
    private array $seen = [];

    private bool $changed = false;

    public function __construct(Paths $paths)
    {
        $this->paths = $paths;
        $this->entries = GuardedFile::readJson($paths->data . '/hashcache.php');
    }

    /**
     * Returns the sha1 of a file and, if $git is set, also git's blob id
     * (sha1 of "blob <size>\0" + content); null if unreadable. Git ids are
     * only computed when asked, and cached alongside the sha1.
     *
     * @param array<int|string, int> $st
     *
     * @return array{0: string, 1: ?string}|null
     */
    public function hash(string $rel, string $abs, array $st, bool $git = false): ?array
    {
        $key = [$st['size'], $st['mtime'], $st['ctime'], $st['ino']];
        $cached = $this->entries[$rel] ?? null;
        if (is_array($cached) && in_array(count($cached), [5, 6], true) && array_slice($cached, 0, 4) === $key && is_string($cached[4])) {
            $gitHash = isset($cached[5]) && is_string($cached[5]) ? $cached[5] : null;
            if (!$git || $gitHash !== null) {
                $this->seen[$rel] = $gitHash === null ? [...$key, $cached[4]] : [...$key, $cached[4], $gitHash];

                return [$cached[4], $gitHash];
            }
        }
        $hashes = $git ? self::hashBoth($abs, $st['size']) : self::sha1Only($abs);
        if ($hashes === null) {
            return null;
        }
        // Files modified within the last seconds may change again within the
        // same mtime second; don't trust the cache for them.
        if ($st['mtime'] < time() - 2 && $st['ctime'] < time() - 2) {
            $this->seen[$rel] = $hashes[1] === null ? [...$key, $hashes[0]] : [...$key, $hashes[0], $hashes[1]];
            $this->changed = true;
        }

        return $hashes;
    }

    /**
     * @return array{0: string, 1: null}|null
     */
    private static function sha1Only(string $abs): ?array
    {
        $h = @sha1_file($abs);

        return $h === false ? null : [$h, null];
    }

    /**
     * Reads the file once for both hashes.
     *
     * @return array{0: string, 1: string}|null
     */
    private static function hashBoth(string $abs, int $size): ?array
    {
        $fh = @fopen($abs, 'rb');
        if ($fh === false) {
            return null;
        }
        $plain = hash_init('sha1');
        $git = hash_init('sha1');
        hash_update($git, 'blob ' . $size . "\0");
        while (!feof($fh)) {
            $chunk = fread($fh, 1048576);
            if ($chunk === false) {
                fclose($fh);

                return null;
            }
            hash_update($plain, $chunk);
            hash_update($git, $chunk);
        }
        fclose($fh);

        return [hash_final($plain), hash_final($git)];
    }

    /**
     * Merges the entries of this walk; $owns($rel) says which entries this
     * walk was responsible for (others are kept).
     *
     * @param callable(string): bool $owns
     */
    public function save(callable $owns): void
    {
        FileLock::with($this->paths, 'hashcache', function () use ($owns): void {
            $file = $this->paths->data . '/hashcache.php';
            $cur = GuardedFile::readJson($file);
            $before = count($cur);
            foreach (array_keys($cur) as $rel) {
                if (!isset($this->seen[$rel]) && $owns((string) $rel)) {
                    unset($cur[$rel]);
                }
            }
            if (!$this->changed && count($cur) === $before) {
                return;
            }
            foreach ($this->seen as $rel => $v) {
                $cur[$rel] = $v;
            }
            GuardedFile::write($file, Json::encode($cur));
        });
    }
}
