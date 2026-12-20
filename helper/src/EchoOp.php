<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Consumes the payload and sends back `back` random bytes (used by sgp probe).
 */
final class EchoOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $ctx = hash_init('sha1');
        $n = 0;
        while (($chunk = $in->read(1048576)) !== '') {
            hash_update($ctx, $chunk);
            $n += strlen($chunk);
        }
        $back = min(max(0, $p->int('back')), 268435456);
        $out->header(['ok' => true, 'received' => $n, 'sha1' => hash_final($ctx)]);
        $chunk = random_bytes(65536);
        while ($back > 0) {
            $k = min($back, 65536);
            $out->write($k === 65536 ? $chunk : substr($chunk, 0, $k));
            $back -= $k;
        }
        $out->close();
    }
}
