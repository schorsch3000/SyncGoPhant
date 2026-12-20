<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Server and helper facts. Every sgp and every helper understand this op:
 * fields may be added, never changed or removed.
 */
final class InfoOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $out->header([
            'ok' => true,
            'helper_version' => Sgp::VERSION,
            'protocol' => Sgp::PROTOCOL,
            'update_protocols' => Sgp::UPDATE_PROTOCOLS,
            'php_version' => PHP_VERSION,
            'os' => PHP_OS,
            'server' => Env::server('SERVER_SOFTWARE'),
            'time' => time(),
            'root' => $c->paths->root,
            'data_dir' => $c->config->dataDir,
            'limits' => [
                'post_max_size' => Env::iniBytes(Env::ini('post_max_size')),
                'upload_max_filesize' => Env::iniBytes(Env::ini('upload_max_filesize')),
                'memory_limit' => Env::iniBytes(Env::ini('memory_limit')),
                'max_execution_time' => (int) Env::ini('max_execution_time'),
                'max_input_time' => (int) Env::ini('max_input_time'),
            ],
            'features' => [
                'exec' => Fs::funcAvailable('exec'),
                'zlib' => function_exists('deflate_init'),
                'set_time_limit' => Fs::funcAvailable('set_time_limit'),
                'lint' => Linter::available(),
                'symlink' => Fs::funcAvailable('symlink') && Fs::funcAvailable('readlink'),
            ],
        ]);
        $out->close();
    }
}
