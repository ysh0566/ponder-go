// SPDX-License-Identifier: MIT
pragma solidity ^0.8.20;

// Test emitter installed on Anvil at the recorded factory and pool addresses.
// The pool's first two storage slots hold its captured token getter results.
contract FlashReplay {
    address public token0;
    address public token1;
    event PoolCreated(address indexed token0, address indexed token1, uint24 indexed fee, int24 tickSpacing, address pool);
    event Flash(address indexed sender, address indexed recipient, uint256 amount0, uint256 amount1, uint256 paid0, uint256 paid1);

    function discover(address a, address b, uint24 fee, int24 spacing, address pool) external {
        emit PoolCreated(a, b, fee, spacing, pool);
    }

    function record(address sender, address recipient, uint256 a, uint256 b, uint256 paidA, uint256 paidB) external {
        emit Flash(sender, recipient, a, b, paidA, paidB);
    }
}
