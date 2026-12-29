package config

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

const ssmTimeout = 5 * time.Second

// fetchSSM reads the environment's secrets from SSM Parameter Store.
func fetchSSM(ctx context.Context, e Environment) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, ssmTimeout)
	defer cancel()
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("set up AWS client: %w", err)
	}
	return readParameters(ctx, ssm.NewFromConfig(cfg), e)
}

// readParameters returns everything directly under /sangh/<env>/, so that
// /sangh/production/JWT_KEY becomes JWT_KEY.
func readParameters(ctx context.Context, client ssm.GetParametersByPathAPIClient, e Environment) (map[string]string, error) {
	prefix := "/sangh/" + string(e) + "/"
	pages := ssm.NewGetParametersByPathPaginator(client, &ssm.GetParametersByPathInput{
		Path:           aws.String(prefix),
		WithDecryption: aws.Bool(true),
		MaxResults:     aws.Int32(10), // the most AWS allows
	})
	vars := map[string]string{}
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("read SSM parameters under %s: %w", prefix, err)
		}
		for _, p := range page.Parameters {
			vars[strings.TrimPrefix(aws.ToString(p.Name), prefix)] = aws.ToString(p.Value)
		}
	}
	return vars, nil
}
