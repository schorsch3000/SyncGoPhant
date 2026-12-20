<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Creates directories (and their parents).
 */
final class MkdirOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $results = [];
        foreach ($p->strings('paths') as $rel) {
            try {
                $abs = $c->paths->safe($rel);
                $existed = is_dir($abs);
                $c->paths->mkdirs($rel);
                if (!$existed) {
                    $c->journal->append('mkdir', $rel, '-', 'dir');
                }
                $st = stat($abs);
                if ($st === false) {
                    throw new HelperError('io', 'cannot stat directory');
                }
                $results[] = ['path' => $rel, 'status' => $existed ? 'exists' : 'ok',
                    'mode' => sprintf('%04o', $st['mode'] & 07777), 'mtime' => $st['mtime']];
            } catch (HelperError $err) {
                $results[] = Store::failure($rel, $err);
            }
        }
        $out->header(['ok' => true, 'results' => $results]);
        $out->close();
    }
}
