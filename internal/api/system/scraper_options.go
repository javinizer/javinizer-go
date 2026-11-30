package system

import (
	contracts "github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func scraperDisplayTitleAndOptionsFromLister(lister scraperutil.ScraperListerInterface, name string, profileChoices, downloadProfileChoices []contracts.ScraperChoice) (string, []contracts.ScraperOption) {
	if lister != nil {
		if result, exists := lister.GetOptions(name); exists {
			options := make([]contracts.ScraperOption, 0, len(result.Options)+10)
			options = append(options, result.Options...)

			options = append(options, scraperUserAgentOptions()...)
			options = append(options, scraperProxyOptions(profileChoices)...)
			options = append(options, scraperDownloadProxyOptions(downloadProfileChoices)...)

			return result.DisplayTitle, options
		}
	}

	options := scraperUserAgentOptions()
	options = append(options, scraperProxyOptions(profileChoices)...)
	options = append(options, scraperDownloadProxyOptions(downloadProfileChoices)...)

	return name, options
}
