package constants

type CommandType string

const (
	CMD_MERCHANT_CREATE          CommandType = "merchant.create"
	CMD_MERCHANT_FETCH           CommandType = "merchant.fetch"
	CMD_MERCHANT_FETCH_BY_ID     CommandType = "merchant.fetch.by_id"
	CMD_MERCHANT_FETCH_BY_EMAIL  CommandType = "merchant.fetch.by_email"
	CMD_MERCHANT_DELETE_BY_ID    CommandType = "merchant.delete.by_id"
	CMD_MERCHANT_DELETE_BY_EMAIL CommandType = "merchant.delete.by_email"
	CMD_MERCHANT_DOMAIN_CREATE   CommandType = "merchant.domain.create"
	CMD_MERCHANT_WALLET_CREATE   CommandType = "merchant.wallet.create"
	CMD_DOMAIN_DEPOSIT_SUMMARY   CommandType = "merchant.domain.deposit.summary"
	CMD_WITHDRAW                 CommandType = "system.withdraw"
	CMD_SWEEP                    CommandType = "system.sweep"
)

func (c CommandType) String() string {
	return string(c)
}
