<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Every write is appended as one JSON line; rotated at MAX_SIZE (one old
 * file is kept).
 */
final class Journal
{
    public const MAX_SIZE = 4194304;

    private Paths $paths;

    private string $user;

    public function __construct(Paths $paths, string $user)
    {
        $this->paths = $paths;
        $this->user = $user;
    }

    /**
     * @param array<string, string> $extra
     */
    public function append(string $op, string $rel, string $old, string $new, array $extra = []): void
    {
        $file = $this->paths->data . '/journal.php';
        $line = Json::encode(array_merge(
            ['t' => time(), 'u' => $this->user, 'op' => $op, 'p' => $rel, 'o' => $old, 'n' => $new],
            $extra
        )) . "\n";
        FileLock::with($this->paths, 'journal', function () use ($file, $line): void {
            clearstatcache(true, $file);
            if (is_file($file) && filesize($file) > self::MAX_SIZE) {
                @rename($file, $this->paths->data . '/journal.1.php');
            }
            $fh = @fopen($file, 'ab');
            if ($fh === false) {
                return;
            }
            $st = fstat($fh);
            if ($st !== false && $st['size'] === 0) {
                fwrite($fh, Sgp::GUARD);
            }
            fwrite($fh, $line);
            fclose($fh);
        });
    }

    /**
     * All entries, oldest first. Each has at least p (path) and t (time).
     *
     * @return list<array<mixed>>
     */
    public function entries(): array
    {
        $out = [];
        foreach (['journal.1.php', 'journal.php'] as $f) {
            $raw = GuardedFile::read($this->paths->data . '/' . $f);
            if ($raw === null) {
                continue;
            }
            foreach (explode("\n", $raw) as $line) {
                $e = json_decode($line, true);
                if (is_array($e) && is_string($e['p'] ?? null) && is_int($e['t'] ?? null)) {
                    $out[] = $e;
                }
            }
        }

        return $out;
    }
}
