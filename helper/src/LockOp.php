<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Sets or removes advisory locks; locks of others need `force`.
 */
final class LockOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $unlock = $p->bool('unlock');
        $force = $p->bool('force');
        $message = $p->str('message');
        $want = $p->strings('paths');
        $results = FileLock::with($c->paths, 'locks', static function () use ($c, $want, $unlock, $force, $message): array {
            $results = [];
            $locks = Locks::read($c->paths);
            foreach ($want as $rel) {
                $c->paths->check($rel);
                $cur = $locks[$rel] ?? null;
                if ($cur !== null && $cur['u'] !== $c->user && !$force) {
                    $results[] = ['path' => $rel, 'status' => 'locked', 'error' => 'locked by ' . $cur['u']];
                    continue;
                }
                if ($unlock) {
                    unset($locks[$rel]);
                } else {
                    $locks[$rel] = ['u' => $c->user, 't' => time(), 'm' => $message];
                }
                $results[] = ['path' => $rel, 'status' => 'ok'];
            }
            Locks::write($c->paths, $locks);

            return $results;
        });
        $out->header(['ok' => true, 'results' => $results]);
        $out->close();
    }
}
