<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Streams one trash entry.
 */
final class TrashGetOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $id = $p->str('id');
        $rel = $p->str('path');
        if (preg_match(Sgp::TRASH_ID, $id) !== 1) {
            throw new HelperError('protocol', 'invalid trash id');
        }
        $c->paths->check($rel);
        $fh = @fopen($c->paths->data . '/trash/' . $id . '/' . $rel . '.php', 'rb');
        if ($fh === false || fread($fh, strlen(Sgp::GUARD)) !== Sgp::GUARD) {
            throw new HelperError('missing', 'no such trash entry');
        }
        $out->header(['ok' => true]);
        while (!feof($fh)) {
            $chunk = fread($fh, 1048576);
            if ($chunk === false || $chunk === '') {
                break;
            }
            $out->write($chunk);
        }
        fclose($fh);
        $out->close();
    }
}
