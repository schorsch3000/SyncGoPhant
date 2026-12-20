<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * One request operation (the "op" of the request header).
 */
interface Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void;
}
