package config

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/stretchr/testify/require"
)

// fakeSSM serves one parameter per page.
type fakeSSM struct {
	params []types.Parameter
	err    error // returned instead of the last page
	inputs []ssm.GetParametersByPathInput
}

func (f *fakeSSM) GetParametersByPath(_ context.Context, in *ssm.GetParametersByPathInput, _ ...func(*ssm.Options)) (*ssm.GetParametersByPathOutput, error) {
	f.inputs = append(f.inputs, *in)
	i := len(f.inputs) - 1
	out := &ssm.GetParametersByPathOutput{Parameters: f.params[i : i+1]}
	if i < len(f.params)-1 {
		out.NextToken = aws.String("more")
	} else if f.err != nil {
		return nil, f.err
	}
	return out, nil
}

func param(name, value string) types.Parameter {
	return types.Parameter{Name: aws.String(name), Value: aws.String(value)}
}

func TestReadParameters(t *testing.T) {
	t.Parallel()
	params := []types.Parameter{param("/sangh/production/JWT_KEY", "one"), param("/sangh/production/ORIGIN_SECRET", "two")}

	t.Run("reads every page, decrypted", func(t *testing.T) {
		t.Parallel()
		fake := &fakeSSM{params: params}
		vars, err := readParameters(t.Context(), fake, Production)
		require.NoError(t, err)
		require.Equal(t, map[string]string{"JWT_KEY": "one", "ORIGIN_SECRET": "two"}, vars)
		require.Len(t, fake.inputs, 2)
		for _, in := range fake.inputs {
			require.Equal(t, "/sangh/production/", aws.ToString(in.Path))
			require.True(t, aws.ToBool(in.WithDecryption))
		}
		require.Equal(t, "more", aws.ToString(fake.inputs[1].NextToken))
	})
	t.Run("a failed page fails the whole read", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")
		vars, err := readParameters(t.Context(), &fakeSSM{params: params, err: boom}, Production)
		require.ErrorIs(t, err, boom)
		require.Nil(t, vars)
	})
}
