<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Deletes files and symlinks (compare-and-swap, files go to the trash) and
 * empty directories. Results are reported per path.
 */
final class DeleteOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $results = [];
        foreach ($p->items('items') as $item) {
            $rel = $item->str('path');
            try {
                $abs = $c->paths->safe($rel);
                $results[] = $item->str('type') === 'd'
                    ? $this->rmdir($c, $rel, $abs)
                    : $this->delete($c, $rel, $abs, $item->str('expect'));
            } catch (HelperError $err) {
                $results[] = ['path' => $rel, 'status' => 'error', 'code' => $err->codeName, 'error' => $err->getMessage()];
            }
        }
        $out->header(['ok' => true, 'results' => $results]);
        $out->close();
    }

    /**
     * @return array<string, mixed>
     */
    private function rmdir(Context $c, string $rel, string $abs): array
    {
        clearstatcache(true, $abs);
        if (!file_exists($abs) && !is_link($abs)) {
            return ['path' => $rel, 'status' => 'missing'];
        }
        if (!is_dir($abs) || is_link($abs)) {
            return ['path' => $rel, 'status' => 'conflict', 'current' => 'other'];
        }
        if (Fs::names($abs) !== []) {
            return ['path' => $rel, 'status' => 'not-empty'];
        }
        if (!@rmdir($abs)) {
            throw new HelperError('io', 'cannot remove directory');
        }
        $c->journal->append('rmdir', $rel, 'dir', '-');

        return ['path' => $rel, 'status' => 'ok'];
    }

    /**
     * @return array<string, mixed>
     */
    private function delete(Context $c, string $rel, string $abs, string $expect): array
    {
        if ($expect === '') {
            throw new HelperError('protocol', 'missing expect');
        }
        $extra = [];
        $lock = new FileLock($c->paths, 'commit');
        try {
            $cur = Fs::current($abs);
            if ($cur === '-') {
                return ['path' => $rel, 'status' => 'missing'];
            }
            if ($cur === 'dir' || $cur === 'other' || ($expect !== '*' && $cur !== $expect)) {
                return ['path' => $rel, 'status' => 'conflict', 'current' => $cur];
            }
            if (is_link($abs)) {
                $extra['ok'] = (string) @readlink($abs);
            }
            $c->trash->store($abs, $rel);
            if (!@unlink($abs)) {
                throw new HelperError('io', 'cannot delete file');
            }
        } finally {
            $lock->release();
        }
        $c->journal->append('delete', $rel, $cur, '-', $extra);

        return ['path' => $rel, 'status' => 'ok'];
    }
}
