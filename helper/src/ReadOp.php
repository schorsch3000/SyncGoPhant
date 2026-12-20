<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Streams one file from an offset (resumable downloads).
 */
final class ReadOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $rel = $p->str('path');
        $offset = max(0, $p->int('offset'));
        $c->paths->check($rel);
        $abs = $c->paths->abs($rel);
        $st = @lstat($abs);
        if ($rel === '' || $c->paths->isReserved($abs) || $st === false || Fs::statType($st) !== 'f') {
            throw new HelperError('missing', 'no such file');
        }
        $fh = @fopen($abs, 'rb');
        if ($fh === false) {
            throw new HelperError('io', 'cannot open file');
        }
        $st = fstat($fh);
        if ($st === false || $offset > $st['size']) {
            fclose($fh);
            throw new HelperError('offset', 'offset beyond end of file');
        }
        fseek($fh, $offset);
        $out->header(['ok' => true, 'size' => $st['size'], 'mtime' => $st['mtime']]);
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
