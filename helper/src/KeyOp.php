<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Lists, adds or removes keys stored in the data dir. Keys in the helper
 * file can only be changed by replacing the helper.
 */
final class KeyOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $action = $p->str('action', 'list');
        $builtin = $c->config->keys;
        $extra = Keys::added($c->paths->data);
        $id = $p->str('id');
        if ($action !== 'list' && preg_match('/^[A-Za-z0-9_.@-]{1,64}$/', $id) !== 1) {
            throw new HelperError('key', 'invalid key id');
        }
        if ($action !== 'list' && isset($builtin[$id])) {
            throw new HelperError('key', 'key ' . $id . ' is in the helper file; change it with sgp helper rotate-key or helper update');
        }
        if ($action === 'add') {
            $secret = $p->str('secret');
            $bin = base64_decode($secret, true);
            if ($bin === false || strlen($bin) < 16) {
                throw new HelperError('key', 'invalid secret');
            }
            if (isset($extra[$id]) && $id !== $c->user && !$p->bool('replace')) {
                throw new HelperError('key', 'key ' . $id . ' exists');
            }
            $extra[$id] = $secret;
            Keys::write($c->paths, $extra);
        } elseif ($action === 'remove') {
            if (!isset($extra[$id])) {
                throw new HelperError('key', 'no such key');
            }
            unset($extra[$id]);
            Keys::write($c->paths, $extra);
        }
        $out->header(['ok' => true, 'builtin' => array_keys($builtin), 'added' => array_keys($extra), 'user' => $c->user]);
        $out->close();
    }
}
