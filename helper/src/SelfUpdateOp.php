<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Replaces this helper: stage a new file next to it (the client tests it over
 * HTTP), then commit (backup + rename) or abort. Versioned separately from
 * the helper (Sgp::UPDATE_PROTOCOLS), so any sgp speaking a shared update
 * protocol can replace any helper.
 */
final class SelfUpdateOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $proto = $p->int('update_protocol');
        if (!in_array($proto, Sgp::UPDATE_PROTOCOLS, true)) {
            throw new HelperError('version', 'helper update protocol ' . $proto . ' is not supported by the helper '
                . Sgp::VERSION . ' (it speaks ' . implode(', ', Sgp::UPDATE_PROTOCOLS) . ')');
        }
        $action = $p->str('action');
        // Refuse downgrades (an older sgp replacing a newer helper), unless asked.
        $client = $p->str('version');
        if ($action === 'stage' && !$p->bool('downgrade') && ($client === '' || version_compare($client, Sgp::VERSION, '<'))) {
            throw new HelperError('version', 'sgp ' . ($client === '' ? '(unknown)' : $client) . ' is older than the helper '
                . Sgp::VERSION . ' on the server: update sgp instead (or force a downgrade)');
        }
        $paths = $c->paths;
        $dir = dirname($paths->self);
        $prefix = basename($paths->stage);
        foreach (Fs::names($dir) as $n) {
            if (strpos($n, $prefix) === 0 && @filemtime($dir . '/' . $n) < time() - 3600) {
                @unlink($dir . '/' . $n);
            }
        }
        if ($action === 'stage') {
            $this->stage($c, $p, $in, $out, $dir, $prefix);

            return;
        }
        $name = $p->str('name');
        if (preg_match('/^' . preg_quote($prefix, '/') . '[a-f0-9]{12}\.php$/', $name) !== 1 || !is_file($dir . '/' . $name)) {
            throw new HelperError('missing', 'no such staged helper');
        }
        if ($action === 'abort') {
            @unlink($dir . '/' . $name);
        } elseif ($action === 'commit') {
            $this->commit($c, $dir . '/' . $name);
        } else {
            throw new HelperError('protocol', 'unknown action');
        }
        $out->header(['ok' => true]);
        $out->close();
    }

    private function stage(Context $c, Params $p, Input $in, Sealer $out, string $dir, string $prefix): void
    {
        $src = '';
        while (($chunk = $in->read(1048576)) !== '') {
            $src .= $chunk;
        }
        if (sha1($src) !== $p->str('sha1') || strpos($src, '<?php') !== 0) {
            throw new HelperError('integrity', 'invalid helper source');
        }
        $name = $prefix . bin2hex(random_bytes(6)) . '.php';
        if (@file_put_contents($dir . '/' . $name, $src) !== strlen($src)) {
            throw new HelperError('io', 'cannot write staged helper');
        }
        $perms = fileperms($c->paths->self);
        if ($perms !== false) {
            @chmod($dir . '/' . $name, $perms & 0777);
        }
        $out->header(['ok' => true, 'name' => $name]);
        $out->close();
    }

    private function commit(Context $c, string $staged): void
    {
        $self = $c->paths->self;
        // Keys in this helper file that the new one may not contain (it was
        // rendered by one user, with only their key) move to the data dir, so
        // nobody loses access. A key id in the new file wins over these.
        $added = Keys::added($c->paths->data);
        $merged = $added + $c->config->keys;
        if ($merged !== $added) {
            Keys::write($c->paths, $merged);
        }
        if (!@copy($self, $self . '.bak')) {
            throw new HelperError('io', 'cannot back up the current helper');
        }
        if (!@rename($staged, $self)) {
            throw new HelperError('io', 'cannot replace the helper');
        }
        if (function_exists('opcache_invalidate')) {
            @opcache_invalidate($self, true);
        }
        $c->journal->append('helper-update', basename($self), '', '');
    }
}
