<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper\Tests;

use SyncGoPhant\Helper\HelperError;
use SyncGoPhant\Helper\Keys;
use SyncGoPhant\Helper\Params;
use SyncGoPhant\Helper\SelfUpdateOp;
use SyncGoPhant\Helper\Sgp;

final class SelfUpdateOpTest extends TempDirTestCase
{
    /**
     * @param array<string, mixed> $params
     */
    private function call(array $params, string $payload = ''): string
    {
        $config = $this->config(['admin' => base64_encode(str_repeat('a', 32))]);
        [$sealer] = self::sealer();
        $c = $this->context($config, 'anna');
        (new SelfUpdateOp())->run($c, new Params($params + ['update_protocol' => 1, 'version' => Sgp::VERSION]), self::input($payload), $sealer);

        return $c->paths->data;
    }

    public function testStageAndCommitKeepsKeysOfTheOldFile(): void
    {
        $new = "<?php // new helper\n";
        $this->call(['action' => 'stage', 'sha1' => sha1($new)], $new);
        $staged = glob($this->dir . '/sgp.new-*.php') ?: [];
        self::assertCount(1, $staged);

        $data = $this->call(['action' => 'commit', 'name' => basename($staged[0])]);
        self::assertSame($new, file_get_contents($this->dir . '/sgp.php'));
        self::assertSame("<?php // helper\n", file_get_contents($this->dir . '/sgp.php.bak'));
        self::assertArrayHasKey('admin', Keys::added($data), 'the admin key of the old file survives');
    }

    public function testRefusesUnknownUpdateProtocol(): void
    {
        $this->expectException(HelperError::class);
        $this->expectExceptionMessage('update protocol');
        $this->call(['action' => 'stage', 'update_protocol' => 99]);
    }

    public function testRefusesDowngradeUnlessForced(): void
    {
        $src = "<?php // old\n";
        try {
            $this->call(['action' => 'stage', 'sha1' => sha1($src), 'version' => '0.0.1'], $src);
            self::fail('downgrade accepted');
        } catch (HelperError $e) {
            self::assertStringContainsString('older', $e->getMessage());
        }
        $this->call(['action' => 'stage', 'sha1' => sha1($src), 'version' => '0.0.1', 'downgrade' => true], $src);
        self::assertCount(1, glob($this->dir . '/sgp.new-*.php') ?: []);
    }

    public function testRefusesCorruptSource(): void
    {
        $this->expectException(HelperError::class);
        $this->call(['action' => 'stage', 'sha1' => sha1('other')], '<?php // x');
    }
}
