<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Lists the advisory locks.
 */
final class LocksOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $out->header(['ok' => true, 'locks' => (object) Locks::read($c->paths), 'user' => $c->user]);
        $out->close();
    }
}
