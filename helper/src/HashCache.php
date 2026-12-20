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
     * @param array<int|string, int> $st
     */
    public function hash(string $rel, string $abs, array $st): ?string
    {
        $key = [$st['size'], $st['mtime'], $st['ctime'], $st['ino']];
        $cached = $this->entries[$rel] ?? null;
        if (is_array($cached) && count($cached) === 5 && array_slice($cached, 0, 4) === $key && is_string($cached[4])) {
            $key[] = $cached[4];
            $this->seen[$rel] = $key;

            return $cached[4];
        }
        $h = @sha1_file($abs);
        if ($h === false) {
            return null;
        }
        // Files modified within the last seconds may change again within the
        // same mtime second; don't trust the cache for them.
        if ($st['mtime'] < time() - 2 && $st['ctime'] < time() - 2) {
            $key[] = $h;
            $this->seen[$rel] = $key;
            $this->changed = true;
        }

        return $h;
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
