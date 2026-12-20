<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Old versions of replaced or deleted files, kept for Sgp::TRASH_DAYS days.
 * One trash dir per request.
 */
final class Trash
{
    private Paths $paths;

    private ?string $dir = null;

    public function __construct(Paths $paths)
    {
        $this->paths = $paths;
    }

    /**
     * Copies the file at $abs into the trash. Symlinks are not copied (that
     * would read through them); the journal records their target instead.
     */
    public function store(string $abs, string $rel): void
    {
        if (is_link($abs)) {
            return;
        }
        if ($this->dir === null) {
            $this->prune();
            $this->dir = $this->paths->data . '/trash/' . gmdate('Ymd-His') . '-' . bin2hex(random_bytes(3));
        }
        $target = $this->dir . '/' . $rel . '.php';
        if (!is_dir(dirname($target)) && !@mkdir(dirname($target), 0755, true) && !is_dir(dirname($target))) {
            throw new HelperError('io', 'cannot create trash dir');
        }
        $src = @fopen($abs, 'rb');
        $dst = @fopen($target, 'wb');
        if ($src === false || $dst === false) {
            throw new HelperError('io', 'cannot copy to trash');
        }
        fwrite($dst, Sgp::GUARD);
        stream_copy_to_stream($src, $dst);
        fclose($src);
        fclose($dst);
    }

    /**
     * Removes trash older than Sgp::TRASH_DAYS, at most once per hour.
     */
    private function prune(): void
    {
        $base = $this->paths->data . '/trash';
        $marker = $this->paths->data . '/trash-pruned.php';
        if (!is_dir($base) || (is_file($marker) && filemtime($marker) > time() - 3600)) {
            return;
        }
        @file_put_contents($marker, Sgp::GUARD);
        $limit = gmdate('Ymd-His', time() - Sgp::TRASH_DAYS * 86400);
        foreach (Fs::names($base) as $n) {
            if (preg_match(Sgp::TRASH_ID, $n) === 1 && substr($n, 0, 15) < $limit) {
                Fs::rmtree($base . '/' . $n);
            }
        }
    }
}
